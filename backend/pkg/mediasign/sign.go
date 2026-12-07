// Package mediasign 提供面向边缘 CDN / Nginx 的媒体 URL 时效防盗链签名与验证能力。
//
// 采用「目录前缀级 HMAC-SHA256 签名」而非单文件签名：
//   - 对点播 HLS，主索引 master.m3u8、各档位 index.m3u8 与全部 .ts 分片共享同一目录前缀；
//   - 对直播流，{app}/{streamKey}.m3u8 与 {app}/{streamKey}*.ts / .flv 共享流前缀；
// 从而使客户端与边缘 CDN 无需为每个 .ts 分片回源重新签发，即可在边缘本地完成防盗链拦截。
package mediasign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// Config 控制媒体防盗链签名策略（默认 Enabled=false 兼容本地开发）。
type Config struct {
	Enabled bool          `yaml:"enabled"`
	Secret  string        `yaml:"secret"`
	TTL     time.Duration `yaml:"ttl"`
}

// SignHLSURL 为点播或直播 HLS URL 附加目录前缀级时效签名（prefix / exp / sign）。
func (c Config) SignHLSURL(rawURL string, now time.Time) string {
	return c.signURL(rawURL, now, hlsPrefixForPath)
}

// SignStreamURL 为直播 FLV 等单流播放 URL 附加去扩展名前缀级签名。
func (c Config) SignStreamURL(rawURL string, now time.Time) string {
	return c.signURL(rawURL, now, streamPrefixForPath)
}

func (c Config) signURL(rawURL string, now time.Time, prefixFn func(string) string) string {
	if !c.Enabled || strings.TrimSpace(c.Secret) == "" || strings.TrimSpace(rawURL) == "" {
		return rawURL
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	ttl := c.TTL
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	prefix := prefixFn(u.Path)
	exp := now.Add(ttl).Unix()
	sig := computeMAC(c.Secret, prefix, exp)

	q := u.Query()
	q.Set("prefix", prefix)
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("sign", sig)
	u.RawQuery = q.Encode()
	return u.String()
}

// Verify 校验目标请求路径是否与合法签名及有效期内前缀匹配。
func (c Config) Verify(requestPath, prefix, expStr, sign string, now time.Time) bool {
	if !c.Enabled {
		return true
	}
	if strings.TrimSpace(c.Secret) == "" || prefix == "" || expStr == "" || sign == "" {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || now.Unix() > exp {
		return false
	}
	cleanPath := path.Clean("/" + strings.TrimLeft(requestPath, "/"))
	cleanPrefix := path.Clean("/" + strings.TrimLeft(prefix, "/"))
	if !strings.HasPrefix(cleanPath, cleanPrefix) {
		return false
	}
	expected := computeMAC(c.Secret, prefix, exp)
	return hmac.Equal([]byte(expected), []byte(strings.ToLower(strings.TrimSpace(sign))))
}

func hlsPrefixForPath(p string) string {
	// 对 /.../video/hls/12/34/master.m3u8 或 /.../video/hls/12/34/720p/index.m3u8
	// 若倒数第二段为档位子目录或文件，统一收敛到目录前缀；若是 /live/streamKey.m3u8 则收敛到 streamKey 前缀。
	clean := path.Clean("/" + strings.TrimLeft(p, "/"))
	dir := path.Dir(clean)
	base := path.Base(clean)
	if base == "index.m3u8" {
		// 720p/index.m3u8 -> 退到上一层版本目录，使 master/各档位/.ts 共享同一 prefix
		parent := path.Dir(dir)
		if parent != "/" && parent != "." {
			return parent + "/"
		}
	}
	if strings.HasSuffix(base, ".m3u8") && !strings.Contains(clean, "/video/hls/") {
		return strings.TrimSuffix(clean, ".m3u8")
	}
	if !strings.HasSuffix(dir, "/") {
		return dir + "/"
	}
	return dir
}

func streamPrefixForPath(p string) string {
	clean := path.Clean("/" + strings.TrimLeft(p, "/"))
	ext := path.Ext(clean)
	if ext != "" {
		return strings.TrimSuffix(clean, ext)
	}
	return clean
}

func computeMAC(secret, prefix string, exp int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(prefix))
	mac.Write([]byte("|"))
	mac.Write([]byte(strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}
