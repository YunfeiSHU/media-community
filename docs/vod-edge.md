# 点播 HTTP/3 网关

遇到列表 500、播放卡顿或协议显示异常时，先查看[点播故障复盘与处理指南](vod-quic-incident.md)。

## 本地启动

先按原流程启动 Portal（默认 `http://127.0.0.1:5173`）、后端和 MinIO。准备浏览器信任的证书和私钥，证书的 SAN 需包含 `127.0.0.1`。在已信任本地 mkcert CA 的环境，可在仓库根目录执行以下命令。

```sh
mkcert -cert-file cert.pem -key-file key.pem 127.0.0.1 localhost
go run ./app/vod-edge -cert cert.pem -key key.pem -fallback-port 8444
```

从 [https://127.0.0.1:8443](https://127.0.0.1:8443) 进入并登录。浏览器按来源隔离本地存储。直接访问 5173 仍走原开发链路。不要将 Vite 开发服务器暴露到公网。

网关代理整个同源站点，页面响应就能通过 `Alt-Svc` 宣告 HTTP/3，有效期 300 秒。DASH、HLS 及相对路径分片继续使用原有的 `/minio-vod/vod-media/...` 路由。独立 CDN 域名需单独开启 HTTP/3。浏览器决定何时尝试 QUIC，首次请求可能使用 HTTP/2。UDP 不通时，浏览器可通过同一 HTTPS 地址使用 TCP，按 ALPN 协商 HTTP/2 或 HTTP/1.1。网关不会重复提交请求或更改播放器选流逻辑。

## 分片快速回退

通过 `-fallback-port 8444` 增加仅支持 TCP 的 HTTPS 入口。默认值为 0，表示只用浏览器原生回退。启用后，网关通过 `Server-Timing: vodFallback` 通知 Portal 注册同源 Service Worker。已有其他根作用域 Worker 时保留原 Worker。需要可信 HTTPS、可用的 Service Worker 及允许连接备用端口的 CSP。备用端口内外必须一致，不能转发至另一个业务。

仅对同源 `/minio-vod/vod-media/` 下使用 CORS 模式的 GET 分片（m4s、mp4、ts）启用。清单、DRM、API、显式 Authorization、If-Range 请求仍走原入口。备用端口只允许主站来源读取媒体，沿用上游鉴权。拒绝携带跨域自定义请求头的预检。

首选请求 250 毫秒内未收到响应头时，额外发一个请求，先收到可用响应的一方继续下载。TCP 胜出后优先使用备用端口 30 秒，然后再次尝试主入口。若备用端口不可用，主入口仍能服务。切换可能带来短暂的重复流量，缓冲不足或跳转到未缓存位置时仍可能等待。

主入口返回完整、未压缩、带强 ETag 和 Content-Length 且支持字节范围的分片时，Worker 会监控流读取。连续 400 毫秒读不到数据或读取报错时，尝试从已交付的字节偏移处续传一次。仅当备用端口返回 206、相同 ETag 和准确的 Content-Range 时才拼接。原本就是范围请求或不满足条件的响应仍交给播放器处理断流。执行 `node --test app/vod-edge/vod-fallback.test.cjs` 验证续传和拒绝拼接错误内容。

验收时先确认页面由 `/vod-fallback.js` 控制，再单独丢弃主端口 UDP。检查分片对应的 Worker 网络请求是否从原端口 h3 转至备用端口 h2。页面看到的合成响应可能显示 http/1.1，以 Worker 实际发出的网络请求为准。分别观察连续播放的 waiting 事件和未缓冲跳转到首个视频帧的时长。关闭备用端口后重新加载页面以注销本项目的 Worker，关掉旧标签页以结束已有控制。

## 部署

在仓库根目录构建。以下示例假设已有 Docker 网络 `media`，生产站点上游为 `http://portal:80`，证书目录为 `/srv/vod-tls`，容器用户 65532 对证书链和私钥有读取权限。

```sh
docker build -f app/vod-edge/Dockerfile -t vod-edge .
docker run --rm --network media -p 443:8443/tcp -p 443:8443/udp -p 8444:8444/tcp \
  -v /srv/vod-tls:/tls:ro vod-edge -listen :8443 -public-port 443 \
  -fallback-port 8444 -origin http://portal:80 -cert /tls/cert.pem -key /tls/key.pem
```

上游应提供页面、媒体、API、DRM 等既有路由并继续执行访问控制。网关不会新增鉴权。若使用四层负载均衡，需同时转发 TCP 和 UDP，并保证同一 QUIC 连接到达同一实例。若 CDN 终止 TLS，在 CDN 上配置面向浏览器的 HTTP/3。证书更新后重启网关加载新证书。

## 验收与回退

1. 运行 `go test -v ./app/vod-edge`，验证真实 TLS/QUIC 连接、Range 响应、查询参数、端口映射和 UDP 绑定失败。
2. 打开浏览器开发者工具 Network，显示 Protocol 列，关闭缓存。播放并刷新，检查页面的 `Alt-Svc` 和后续 `.mpd`、`.m3u8`、`.m4s` 请求的 `h3`。若只看到 `h2`，检查证书信任、浏览器 QUIC 设置和 UDP 转发。
3. 在测试网络阻断 UDP 但保留 TCP，重新建立连接并播放，确认分片仍能通过 `h2` 或 `http/1.1` 加载。客户端探测失败可能引入延迟。
4. 主动停用 QUIC 时以 `-http3=false` 重启。此时或 UDP 监听失败时，网关返回 `Alt-Svc: clear`，保留两种 TCP 协议。
