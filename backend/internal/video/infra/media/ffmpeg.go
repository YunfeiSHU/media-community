package media

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/example/media-platform/internal/video/config"
	"github.com/example/media-platform/internal/video/infra/storage"
)

// FFmpegTranscoder 调用本机 ffmpeg 生成多码率、GOP 对齐的 HLS。
//
// 采用单次解码 + filter_complex split 并行编码多档位（ABR），并通过固定 GOP 周期、
// 禁用场景切换插帧与 independent_segments 保障边缘 CDN 与客户端平滑切换档位。
// 前置：机器上已安装 ffmpeg 且可执行（Windows 上需加入 PATH，或配置 transcoder.ffmpeg_path 绝对路径）。
type FFmpegTranscoder struct {
	cfg   config.Transcoder
	store *storage.Storage
	log   *slog.Logger
}

// Name 返回驱动名。
func (t *FFmpegTranscoder) Name() string { return "real" }

type sourceInfo struct {
	DurationSec float64
	FPS         float64
	HasAudio    bool
}

// Transcode 下载原片 → 单次解码多档位并行转码 → 上传版本化 HLS 产物。
func (t *FFmpegTranscoder) Transcode(ctx context.Context, req Request, progress func(int)) (*Result, error) {
	if _, err := exec.LookPath(t.cfg.FFmpegPath); err != nil {
		return nil, fmt.Errorf("找不到 ffmpeg 可执行文件 %q，请安装或改用 transcoder.driver=mock: %w", t.cfg.FFmpegPath, err)
	}

	workDir := filepath.Join(t.cfg.WorkDir, fmt.Sprintf("video-%d-task-%d", req.VideoID, req.TaskID))
	// 必须是绝对路径：runABR 会把 ffmpeg 的 cmd.Dir 设成 outDir，
	// 若 src 是相对路径（默认 work_dir=./.work），切目录后就找不到输入文件了。
	if abs, absErr := filepath.Abs(workDir); absErr == nil {
		workDir = abs
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建转码工作目录失败: %w", err)
	}
	defer func() {
		if rmErr := os.RemoveAll(workDir); rmErr != nil {
			t.log.Warn("cleanup_work_dir_failed", "dir", workDir, "error", rmErr)
		}
	}()

	// 1) 下载原片
	ext := filepath.Ext(req.SourceObject)
	if ext == "" {
		ext = ".mp4"
	}
	srcPath := filepath.Join(workDir, "source"+ext)
	t.log.Info("transcode_download_source", "videoId", req.VideoID, "taskId", req.TaskID, "object", req.SourceObject)
	if err := t.store.Download(ctx, req.SourceObject, srcPath); err != nil {
		return nil, err
	}

	// 2) 探测时长、帧率与音轨（用于精确 GOP 对齐与进度换算；失败不阻断）
	info, err := t.probeSourceInfo(ctx, srcPath)
	if err != nil {
		t.log.Warn("ffmpeg_probe_source_failed", "videoId", req.VideoID, "error", err)
	}

	// 3) 创建各档位子目录并执行单次解码多码率并行转码
	outDir := filepath.Join(workDir, "hls")
	for _, p := range DefaultProfiles {
		if err := os.MkdirAll(filepath.Join(outDir, p.Name), 0o755); err != nil {
			return nil, fmt.Errorf("创建档位目录失败: %w", err)
		}
	}

	if err := t.runABR(ctx, srcPath, outDir, info, progress); err != nil {
		return nil, fmt.Errorf("ABR 并行转码失败: %w", err)
	}

	// 4) 确保存在主索引（优先使用 ffmpeg -master_pl_name 生成的包含 CODECS/INDEPENDENT-SEGMENTS 的 master.m3u8）
	masterPath := filepath.Join(outDir, "master.m3u8")
	if _, statErr := os.Stat(masterPath); os.IsNotExist(statErr) {
		master := buildMasterPlaylist(func(p Profile) string { return p.Name + "/index.m3u8" })
		if err := os.WriteFile(masterPath, []byte(master), 0o644); err != nil {
			return nil, fmt.Errorf("写入主索引失败: %w", err)
		}
	}

	// 5) 上传版本化 HLS 目录（video/hls/{videoID}/{taskID}/）
	prefix := HLSVersionedPrefix(req.VideoID, req.TaskID)
	if err := t.uploadDir(ctx, outDir, prefix); err != nil {
		return nil, err
	}

	sources := make([]Source, 0, len(DefaultProfiles))
	for _, p := range DefaultProfiles {
		sources = append(sources, Source{
			Profile:   p.Name,
			Object:    fmt.Sprintf("%s/%s/index.m3u8", prefix, p.Name),
			Width:     p.Width,
			Height:    p.Height,
			Bandwidth: p.Bandwidth(),
		})
	}

	if progress != nil {
		progress(100)
	}
	t.log.Info("ffmpeg_transcode_done", "videoId", req.VideoID, "taskId", req.TaskID, "prefix", prefix, "durationSec", info.DurationSec)

	return &Result{
		MasterObject: prefix + "/master.m3u8",
		Duration:     int(info.DurationSec + 0.5),
		Sources:      sources,
	}, nil
}

// runABR 通过单次解码 + filter_complex split 一次性输出所有 HLS 档位，并通过 -progress 解析进度。
func (t *FFmpegTranscoder) runABR(
	ctx context.Context,
	src, outDir string,
	info sourceInfo,
	onProgress func(int),
) error {
	timeout := t.cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := buildABRArgs(src, info, t.cfg, DefaultProfiles)
	cmd := exec.CommandContext(ctx, t.cfg.FFmpegPath, args...)
	cmd.Dir = outDir

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("获取 ffmpeg stdout 失败: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 ffmpeg 失败: %w", err)
	}

	if info.DurationSec > 0 && onProgress != nil {
		go parseOutTime(stdout, info.DurationSec, onProgress)
	} else {
		go func() { _, _ = io.Copy(io.Discard, stdout) }()
	}

	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("%w (stderr: %s)", err, truncate(stderr.String(), 600))
	}
	return nil
}

// buildABRArgs 构建单解码多编码、严格 GOP 对齐且独立分片的 FFmpeg 参数列表。
func buildABRArgs(src string, info sourceInfo, cfg config.Transcoder, profiles []Profile) []string {
	segSec := cfg.SegmentSeconds
	if segSec <= 0 {
		segSec = 4
	}
	gopSec := cfg.GOPSeconds
	if gopSec <= 0 {
		gopSec = 2
	}
	preset := strings.TrimSpace(cfg.Preset)
	if preset == "" {
		preset = "veryfast"
	}
	fps := info.FPS
	if fps <= 0 {
		fps = 30
	}
	gopFrames := int(math.Round(fps * float64(gopSec)))
	if gopFrames < 1 {
		gopFrames = 1
	}

	// filter_complex: [0:v]split=N[v0]...[vN-1];[v0]scale=...[v0out]...
	var filterParts []string
	splitLabels := make([]string, 0, len(profiles))
	for i := range profiles {
		splitLabels = append(splitLabels, fmt.Sprintf("[v%d]", i))
	}
	filterParts = append(filterParts, fmt.Sprintf("[0:v]split=%d%s", len(profiles), strings.Join(splitLabels, "")))
	for i, p := range profiles {
		filterParts = append(filterParts, fmt.Sprintf(
			"[v%d]scale=w=%d:h=%d:force_original_aspect_ratio=decrease,scale=trunc(iw/2)*2:trunc(ih/2)*2[v%dout]",
			i, p.Width, p.Height, i,
		))
	}

	args := []string{
		"-hide_banner", "-y",
		"-i", src,
		"-filter_complex", strings.Join(filterParts, ";"),
	}

	var varStreams []string
	forceKeyExpr := fmt.Sprintf("expr:gte(t,n_forced*%d)", gopSec)

	for i, p := range profiles {
		args = append(args,
			"-map", fmt.Sprintf("[v%dout]", i),
			fmt.Sprintf("-c:v:%d", i), "libx264",
			fmt.Sprintf("-preset:v:%d", i), preset,
			fmt.Sprintf("-profile:v:%d", i), "main",
			fmt.Sprintf("-b:v:%d", i), fmt.Sprintf("%dk", p.VideoKbps),
			fmt.Sprintf("-maxrate:v:%d", i), fmt.Sprintf("%dk", p.VideoKbps*11/10),
			fmt.Sprintf("-bufsize:v:%d", i), fmt.Sprintf("%dk", p.VideoKbps*2),
			fmt.Sprintf("-g:v:%d", i), strconv.Itoa(gopFrames),
			fmt.Sprintf("-keyint_min:v:%d", i), strconv.Itoa(gopFrames),
			fmt.Sprintf("-sc_threshold:v:%d", i), "0",
			fmt.Sprintf("-force_key_frames:v:%d", i), forceKeyExpr,
		)
		if info.HasAudio {
			args = append(args,
				"-map", "0:a:0",
				fmt.Sprintf("-c:a:%d", i), "aac",
				fmt.Sprintf("-b:a:%d", i), fmt.Sprintf("%dk", p.AudioKbps),
				fmt.Sprintf("-ar:a:%d", i), "48000",
				fmt.Sprintf("-ac:a:%d", i), "2",
			)
			varStreams = append(varStreams, fmt.Sprintf("v:%d,a:%d,name:%s", i, i, p.Name))
		} else {
			varStreams = append(varStreams, fmt.Sprintf("v:%d,name:%s", i, p.Name))
		}
	}

	args = append(args,
		"-f", "hls",
		"-hls_time", strconv.Itoa(segSec),
		"-hls_playlist_type", "vod",
		"-hls_list_size", "0",
		"-hls_flags", "independent_segments",
		"-hls_segment_filename", "%v/%d.ts",
		"-master_pl_name", "master.m3u8",
		"-var_stream_map", strings.Join(varStreams, " "),
		"-progress", "pipe:1", "-nostats",
		"%v/index.m3u8",
	)
	return args
}

// probeSourceInfo 用 ffmpeg 自身的输出解析时长、帧率及音轨（避免额外依赖 ffprobe）。
func (t *FFmpegTranscoder) probeSourceInfo(ctx context.Context, src string) (sourceInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, t.cfg.FFmpegPath, "-hide_banner", "-i", src)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	// 没有指定输出文件，ffmpeg 必然返回非 0，这里只关心 stderr 里的流信息
	_ = cmd.Run()

	return parseSourceInfo(stderr.String())
}

func parseSourceInfo(stderr string) (sourceInfo, error) {
	info := sourceInfo{
		HasAudio: audioStreamPattern.MatchString(stderr),
	}
	if matches := fpsPattern.FindStringSubmatch(stderr); len(matches) == 2 {
		if fps, err := strconv.ParseFloat(matches[1], 64); err == nil && fps > 0 {
			info.FPS = fps
		}
	}
	matches := durationPattern.FindStringSubmatch(stderr)
	if len(matches) != 4 {
		return info, fmt.Errorf("未能从 ffmpeg 输出中解析时长")
	}
	hours, _ := strconv.ParseFloat(matches[1], 64)
	minutes, _ := strconv.ParseFloat(matches[2], 64)
	seconds, _ := strconv.ParseFloat(matches[3], 64)
	info.DurationSec = hours*3600 + minutes*60 + seconds
	return info, nil
}

// uploadDir 把本地 HLS 目录整体上传到对象存储，保持相对路径。
func (t *FFmpegTranscoder) uploadDir(ctx context.Context, localDir, keyPrefix string) error {
	return filepath.WalkDir(localDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(localDir, path)
		if err != nil {
			return err
		}
		key := keyPrefix + "/" + filepath.ToSlash(rel)

		if err := t.store.PutFile(ctx, key, path, contentTypeOf(path)); err != nil {
			return err
		}
		return nil
	})
}

var (
	durationPattern    = regexp.MustCompile(`Duration:\s*(\d+):(\d+):(\d+\.\d+)`)
	fpsPattern         = regexp.MustCompile(`Video:.*?(\d+(?:\.\d+)?)\s*(?:fps|tbr)`)
	audioStreamPattern = regexp.MustCompile(`Stream #\d+:\d+.*:\s*Audio:`)
)

const outTimePrefix = "out_time="

// parseOutTime 从 ffmpeg -progress 输出流中解析已处理时长并换算百分比。
func parseOutTime(r io.Reader, totalSec float64, onProgress func(int)) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, outTimePrefix) {
			continue
		}
		secs, ok := parseClock(strings.TrimPrefix(line, outTimePrefix))
		if !ok || totalSec <= 0 {
			continue
		}
		pct := int(secs / totalSec * 100)
		if pct < 0 {
			pct = 0
		}
		if pct > 99 {
			pct = 99
		}
		onProgress(pct)
	}
}

// parseClock 解析 "HH:MM:SS.micro" 为秒。
func parseClock(s string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0, false
	}
	hours, err1 := strconv.ParseFloat(parts[0], 64)
	minutes, err2 := strconv.ParseFloat(parts[1], 64)
	seconds, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, false
	}
	return hours*3600 + minutes*60 + seconds, true
}

// contentTypeOf 按扩展名推断 MIME，供 HLS 播放器正确解析。
func contentTypeOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	case ".ts":
		return "video/mp2t"
	case ".mp4":
		return "video/mp4"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".png":
		return "image/png"
	default:
		return "application/octet-stream"
	}
}

func truncate(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}
