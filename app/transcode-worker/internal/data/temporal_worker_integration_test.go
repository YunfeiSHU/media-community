package data

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/client"
	"google.golang.org/grpc"
)

func TestTemporalVodTranscodeWorkflow_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run Temporal/MinIO/ffmpeg integration test")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	temporalAddr := strings.TrimSpace(os.Getenv("TEMPORAL_ADDR"))
	if temporalAddr == "" {
		temporalAddr = "127.0.0.1:7233"
	}

	tmp := t.TempDir()
	src := filepath.Join(tmp, "source.mp4")
	gen := exec.Command("ffmpeg", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x180:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=1000:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", src,
	)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("synthesize source failed: %v: %s", err, string(out))
	}
	sourceBytes, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read source: %v", err)
	}

	var mu sync.Mutex
	objects := map[string][]byte{}
	s3Server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		switch r.Method {
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		}
	}))
	defer s3Server.Close()
	rawKey := "raw/guest/temporal_it.mp4"
	objects["/raw-upload/"+rawKey] = sourceBytes

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = lis.Close() }()
	gsrv := grpc.NewServer()
	fakeVod := &fakeVodService{}
	vodv1.RegisterVodServiceServer(gsrv, fakeVod)
	go func() { _ = gsrv.Serve(lis) }()
	defer gsrv.Stop()

	t.Setenv("MINIO_ENDPOINT", s3Server.URL)
	t.Setenv("MINIO_ACCESS_KEY", "minioadmin")
	t.Setenv("MINIO_SECRET_KEY", "minioadmin")
	t.Setenv("VOD_FFMPEG_MODE", "host")
	t.Setenv("VOD_FFMPEG_DOCKER_CONTAINER", "")
	t.Setenv("VOD_FFMPEG_BIN", "ffmpeg")
	t.Setenv("VOD_GRPC_ADDR", lis.Addr().String())

	workerSrv, err := NewTemporalWorkerServer(temporalAddr, biz.VodTranscodeTaskQueue)
	if err != nil {
		t.Fatalf("create temporal worker failed: %v", err)
	}
	workerCtx, workerCancel := context.WithCancel(context.Background())
	defer workerCancel()
	workerDone := make(chan error, 1)
	go func() { workerDone <- workerSrv.Start(workerCtx) }()
	defer func() {
		workerCancel()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		_ = workerSrv.Stop(stopCtx)
		select {
		case err := <-workerDone:
			_ = err
		case <-time.After(2 * time.Second):
		}
	}()

	sdkClient, err := client.Dial(client.Options{HostPort: temporalAddr})
	if err != nil {
		t.Fatalf("dial temporal failed: %v", err)
	}
	defer sdkClient.Close()

	videoID := "vid_temporal_it_" + randomHex(4)
	runCtx, runCancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer runCancel()
	run, err := sdkClient.ExecuteWorkflow(runCtx, client.StartWorkflowOptions{
		ID:        "wf-vod-" + videoID,
		TaskQueue: biz.VodTranscodeTaskQueue,
	}, biz.VodTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:      videoID,
		RawObjectKey: rawKey,
		EnableDRM:    false,
	})
	if err != nil {
		t.Fatalf("ExecuteWorkflow failed: %v", err)
	}
	if err := run.Get(runCtx, nil); err != nil {
		t.Fatalf("workflow failed: %v", err)
	}

	fakeVod.mu.Lock()
	transcode := fakeVod.transcode
	audit := fakeVod.audit
	moderation := fakeVod.moderation
	fakeVod.mu.Unlock()
	if transcode == nil || !transcode.GetSuccess() || transcode.GetVideoId() != videoID {
		t.Fatalf("unexpected UpdateTranscodeResult callback: %+v", transcode)
	}
	if audit != nil {
		t.Fatalf("workflow must not call ApplyModerationResult directly: %+v", audit)
	}
	if moderation == nil || moderation.GetVideoId() != videoID {
		t.Fatalf("unexpected SubmitModeration callback: %+v", moderation)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, suffix := range []string{"cover.jpg", "sprite.jpg", "master.m3u8", "init.mp4"} {
		key := "/vod-media/" + videoID + "/" + suffix
		if len(objects[key]) == 0 {
			t.Fatalf("missing uploaded object %s", key)
		}
	}
	foundSegment := false
	for key := range objects {
		if strings.HasPrefix(key, "/vod-media/"+videoID+"/seg_") && strings.HasSuffix(key, ".m4s") {
			foundSegment = true
		}
	}
	if !foundSegment {
		t.Fatalf("no CMAF segments uploaded for %s", videoID)
	}
}
