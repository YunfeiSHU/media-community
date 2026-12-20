package data

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func registerThumbnailSuccess(env *testsuite.TestWorkflowEnvironment) {
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) (biz.VodThumbnailOutput, error) {
		return biz.VodThumbnailOutput{}, nil
	}, activity.RegisterOptions{Name: biz.VodThumbnailActivityName})
}

func TestVodFastPublishWorkflow_SetsFastTierAndInvokesTranscodeActivity(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	registerThumbnailSuccess(env)
	env.RegisterWorkflowWithOptions(biz.VodFastPublishWorkflow, workflow.RegisterOptions{
		Name: biz.VodFastPublishWorkflowName,
	})
	var got biz.VodTranscodeInput
	calls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
		calls++
		got = input
		return nil
	}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
	moderationCalls := 0
	var moderationInput biz.VodTranscodeInput
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
		moderationCalls++
		moderationInput = input
		return nil
	}, activity.RegisterOptions{Name: biz.VodModerationActivityName})

	env.ExecuteWorkflow(biz.VodFastPublishWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_fast",
		RawObjectKey: "raw/guest/vid_fast.mp4",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("fast publish workflow did not complete")
	}
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("fast publish workflow failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("transcode activity calls = %d, want 1", calls)
	}
	if got.VideoID != "vid_fast" || got.RawObjectKey != "raw/guest/vid_fast.mp4" || got.Tier != "fast" {
		t.Fatalf("unexpected fast activity input: %+v", got)
	}
	if moderationCalls != 1 || moderationInput.VideoID != "vid_fast" {
		t.Fatalf("moderation activity calls=%d input=%+v, want 1 for vid_fast",
			moderationCalls, moderationInput)
	}
}

func TestVodHeatUpgradeWorkflow_SetsHQTierAndInvokesHeatActivity(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodHeatUpgradeWorkflow, workflow.RegisterOptions{
		Name: biz.VodHeatUpgradeWorkflowName,
	})
	var got biz.VodTranscodeInput
	calls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
		calls++
		got = input
		return nil
	}, activity.RegisterOptions{Name: biz.VodHeatUpgradeActivityName})

	env.ExecuteWorkflow(biz.VodHeatUpgradeWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_hq",
		RawObjectKey: "raw/guest/vid_hq.mp4",
		EnableDRM:    true,
		HeatScore:    88,
		EnableHEVC:   true,
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("heat upgrade workflow did not complete")
	}
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("heat upgrade workflow failed: %v", err)
	}
	if calls != 1 {
		t.Fatalf("heat upgrade activity calls = %d, want 1", calls)
	}
	if got.VideoID != "vid_hq" || got.Tier != "hq" || got.HeatScore != 88 ||
		!got.EnableDRM || !got.EnableHEVC {
		t.Fatalf("unexpected heat upgrade activity input: %+v", got)
	}
}

func TestVodTranscodeInput_JSONTieredFieldsCompatibility(t *testing.T) {
	input := biz.VodTranscodeInput{
		VideoID:      "vid_json",
		RawObjectKey: "raw/x.mp4",
		EnableDRM:    true,
		Tier:         "hq",
		HeatScore:    55,
		EnableHEVC:   true,
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	text := string(encoded)
	for _, key := range []string{`"Tier"`, `"tier"`, `"HeatScore"`, `"heat_score"`, `"EnableHEVC"`, `"enable_hevc"`} {
		if !strings.Contains(text, key) {
			t.Fatalf("marshaled input missing %s: %s", key, text)
		}
	}
	for _, raw := range []string{
		`{"VideoID":"vid_json","RawObjectKey":"raw/x.mp4","EnableDRM":true,"Tier":"hq","HeatScore":55,"EnableHEVC":true}`,
		`{"video_id":"vid_json","raw_object_key":"raw/x.mp4","enable_drm":true,"tier":"hq","heat_score":55,"enable_hevc":true}`,
	} {
		var decoded biz.VodTranscodeInput
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("unmarshal %s failed: %v", raw, err)
		}
		if decoded.VideoID != "vid_json" || decoded.Tier != "hq" ||
			decoded.HeatScore != 55 || !decoded.EnableHEVC || !decoded.EnableDRM {
			t.Fatalf("unexpected decoded input: %+v", decoded)
		}
	}
}

func TestVodTranscodeWorkflow_TransientFailureRetriesWithoutMarkingFailed(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodTranscodeWorkflowName,
	})
	registerThumbnailSuccess(env)
	var mu sync.Mutex
	attempts := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		attempts++
		current := attempts
		mu.Unlock()
		if current == 1 {
			return errors.New("ffmpeg exited with code 1")
		}
		return nil
	}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
	reportCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeFailureInput) error {
		mu.Lock()
		reportCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.ReportTranscodeFailedActivityName})
	moderationCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		moderationCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.VodModerationActivityName})

	env.ExecuteWorkflow(biz.VodTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_retry",
		RawObjectKey: "raw/guest/vid_retry.mp4",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("workflow did not complete")
	}
	if err := env.GetWorkflowError(); err != nil {
		t.Fatalf("workflow should succeed on retry: %v", err)
	}
	mu.Lock()
	gotAttempts, gotReports, gotModeration := attempts, reportCalls, moderationCalls
	mu.Unlock()
	if gotAttempts != 2 {
		t.Fatalf("transcode attempts = %d, want 2", gotAttempts)
	}
	if gotReports != 0 {
		t.Fatalf("ReportTranscodeFailedActivity calls = %d, want 0 after transient recovery", gotReports)
	}
	if gotModeration != 1 {
		t.Fatalf("moderation activity calls = %d, want 1", gotModeration)
	}
}

func TestVodTranscodeWorkflow_AllAttemptsFailReportsOnce(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodTranscodeWorkflowName,
	})
	registerThumbnailSuccess(env)
	var mu sync.Mutex
	attempts := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		return errors.New("ffmpeg crashed")
	}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
	reportCalls := 0
	var reportInput biz.VodTranscodeFailureInput
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeFailureInput) error {
		mu.Lock()
		reportCalls++
		reportInput = input
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.ReportTranscodeFailedActivityName})
	moderationCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		moderationCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.VodModerationActivityName})

	env.ExecuteWorkflow(biz.VodTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_all_fail",
		RawObjectKey: "raw/guest/vid_all_fail.mp4",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("workflow did not complete")
	}
	if err := env.GetWorkflowError(); err == nil {
		t.Fatalf("expected workflow error after terminal transcode failure")
	}
	mu.Lock()
	gotAttempts, gotReports, gotModeration, gotInput := attempts, reportCalls, moderationCalls, reportInput
	mu.Unlock()
	if gotAttempts != 3 {
		t.Fatalf("transcode attempts = %d, want 3", gotAttempts)
	}
	if gotReports != 1 {
		t.Fatalf("ReportTranscodeFailedActivity calls = %d, want 1", gotReports)
	}
	if gotInput.VideoID != "vid_all_fail" || !strings.Contains(gotInput.ErrorMessage, "ffmpeg crashed") {
		t.Fatalf("unexpected failure report input: %+v", gotInput)
	}
	if gotModeration != 0 {
		t.Fatalf("moderation activity calls = %d, want 0 after failure", gotModeration)
	}
}

func TestVodTranscodeWorkflow_NonRetryableFailureAttemptsOnce(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodTranscodeWorkflowName,
	})
	registerThumbnailSuccess(env)
	var mu sync.Mutex
	attempts := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		attempts++
		mu.Unlock()
		return temporal.NewNonRetryableApplicationError(
			"corrupt input: no video stream",
			biz.NonRetryableTranscodeErrorType, nil,
		)
	}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
	reportCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeFailureInput) error {
		mu.Lock()
		reportCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.ReportTranscodeFailedActivityName})

	env.ExecuteWorkflow(biz.VodTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_corrupt",
		RawObjectKey: "raw/guest/vid_corrupt.mp4",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("workflow did not complete")
	}
	if err := env.GetWorkflowError(); err == nil {
		t.Fatalf("expected workflow error for corrupt input")
	}
	mu.Lock()
	gotAttempts, gotReports := attempts, reportCalls
	mu.Unlock()
	if gotAttempts != 1 {
		t.Fatalf("corrupt input attempts = %d, want 1 (non-retryable)", gotAttempts)
	}
	if gotReports != 1 {
		t.Fatalf("ReportTranscodeFailedActivity calls = %d, want 1", gotReports)
	}
}

func TestVodHeatUpgradeWorkflow_TerminalFailureReportsRelease(t *testing.T) {
	t.Run("retryable failure rolls back after retries exhausted", func(t *testing.T) {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(biz.VodHeatUpgradeWorkflow, workflow.RegisterOptions{
			Name: biz.VodHeatUpgradeWorkflowName,
		})
		var mu sync.Mutex
		attempts := 0
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
			mu.Lock()
			attempts++
			mu.Unlock()
			return errors.New("simulated HQ encode failure")
		}, activity.RegisterOptions{Name: biz.VodHeatUpgradeActivityName})
		reportCalls := 0
		var reportInput biz.VodHeatUpgradeFailureInput
		env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodHeatUpgradeFailureInput) error {
			mu.Lock()
			reportCalls++
			reportInput = input
			mu.Unlock()
			return nil
		}, activity.RegisterOptions{Name: biz.ReportHeatUpgradeFailedActivityName})

		env.ExecuteWorkflow(biz.VodHeatUpgradeWorkflowName, biz.VodTranscodeInput{
			VideoID: "vid_hq_retry", RawObjectKey: "raw/guest/vid_hq_retry.mp4",
		})
		if !env.IsWorkflowCompleted() {
			t.Fatalf("workflow did not complete")
		}
		if err := env.GetWorkflowError(); err == nil {
			t.Fatalf("expected workflow error after retry exhaustion")
		}
		mu.Lock()
		gotAttempts, gotReports, gotInput := attempts, reportCalls, reportInput
		mu.Unlock()
		if gotAttempts != 3 {
			t.Fatalf("HQ attempts = %d, want 3", gotAttempts)
		}
		if gotReports != 1 {
			t.Fatalf("ReportHeatUpgradeFailedActivity calls = %d, want 1", gotReports)
		}
		if gotInput.VideoID != "vid_hq_retry" || gotInput.Permanent {
			t.Fatalf("unexpected HQ failure report: %+v", gotInput)
		}
	})

	t.Run("raw object missing marks permanent without retrying", func(t *testing.T) {
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.RegisterWorkflowWithOptions(biz.VodHeatUpgradeWorkflow, workflow.RegisterOptions{
			Name: biz.VodHeatUpgradeWorkflowName,
		})
		var mu sync.Mutex
		attempts := 0
		env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
			mu.Lock()
			attempts++
			mu.Unlock()
			return temporal.NewNonRetryableApplicationError(
				biz.RawObjectNotFoundMarker+": NoSuchKey",
				biz.NonRetryableTranscodeErrorType, nil,
			)
		}, activity.RegisterOptions{Name: biz.VodHeatUpgradeActivityName})
		reportCalls := 0
		var reportInput biz.VodHeatUpgradeFailureInput
		env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodHeatUpgradeFailureInput) error {
			mu.Lock()
			reportCalls++
			reportInput = input
			mu.Unlock()
			return nil
		}, activity.RegisterOptions{Name: biz.ReportHeatUpgradeFailedActivityName})

		env.ExecuteWorkflow(biz.VodHeatUpgradeWorkflowName, biz.VodTranscodeInput{
			VideoID: "vid_hq_raw_missing", RawObjectKey: "raw/guest/expired.mp4",
		})
		if !env.IsWorkflowCompleted() {
			t.Fatalf("workflow did not complete")
		}
		if err := env.GetWorkflowError(); err == nil {
			t.Fatalf("expected workflow error for missing raw object")
		}
		mu.Lock()
		gotAttempts, gotReports, gotInput := attempts, reportCalls, reportInput
		mu.Unlock()
		if gotAttempts != 1 {
			t.Fatalf("raw-missing attempts = %d, want 1", gotAttempts)
		}
		if gotReports != 1 {
			t.Fatalf("ReportHeatUpgradeFailedActivity calls = %d, want 1", gotReports)
		}
		if gotInput.VideoID != "vid_hq_raw_missing" || !gotInput.Permanent {
			t.Fatalf("unexpected permanent HQ failure report: %+v", gotInput)
		}
	})
}

func TestVodTranscodeWorkflow_ParallelFanOutConcurrentAndSkipThumbnails(t *testing.T) {
	workflows := []struct {
		name           string
		registerName   string
		workflowFn     any
		wantTier       string
		checkThumbTier bool
	}{
		{
			name:         "standard",
			registerName: biz.VodTranscodeWorkflowName,
			workflowFn:   biz.VodTranscodeWorkflow,
		},
		{
			name:           "fast publish",
			registerName:   biz.VodFastPublishWorkflowName,
			workflowFn:     biz.VodFastPublishWorkflow,
			wantTier:       "fast",
			checkThumbTier: true,
		},
	}

	for _, tc := range workflows {
		t.Run(tc.name, func(t *testing.T) {
			var suite testsuite.WorkflowTestSuite
			env := suite.NewTestWorkflowEnvironment()
			env.RegisterWorkflowWithOptions(tc.workflowFn, workflow.RegisterOptions{Name: tc.registerName})

			var (
				mu              sync.Mutex
				thumbCalls      int
				transcodeCalls  int
				moderationCalls int
				thumbInput      biz.VodTranscodeInput
				transcodeInput  biz.VodTranscodeInput
				moderationInput biz.VodTranscodeInput
			)
			thumbStarted := make(chan struct{})
			transcodeStarted := make(chan struct{})
			var thumbOnce, transcodeOnce sync.Once
			env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) (biz.VodThumbnailOutput, error) {
				mu.Lock()
				thumbCalls++
				thumbInput = input
				mu.Unlock()
				thumbOnce.Do(func() { close(thumbStarted) })
				select {
				case <-transcodeStarted:
				case <-time.After(2 * time.Second):
					return biz.VodThumbnailOutput{}, errors.New("transcode branch did not start concurrently")
				}
				return biz.VodThumbnailOutput{
					CoverPath:   "/vod-media/vid_fanout/cover.jpg",
					SpritePath:  "/vod-media/vid_fanout/sprites.vtt",
					SpriteCount: 2,
				}, nil
			}, activity.RegisterOptions{Name: biz.VodThumbnailActivityName})
			env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
				mu.Lock()
				transcodeCalls++
				transcodeInput = input
				mu.Unlock()
				transcodeOnce.Do(func() { close(transcodeStarted) })
				select {
				case <-thumbStarted:
				case <-time.After(2 * time.Second):
					return errors.New("thumbnail branch did not start concurrently")
				}
				return nil
			}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
			env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeInput) error {
				mu.Lock()
				moderationCalls++
				moderationInput = input
				mu.Unlock()
				return nil
			}, activity.RegisterOptions{Name: biz.VodModerationActivityName})

			env.ExecuteWorkflow(tc.registerName, biz.VodTranscodeInput{
				VideoID:      "vid_fanout",
				RawObjectKey: "raw/guest/vid_fanout.mp4",
			})
			if !env.IsWorkflowCompleted() {
				t.Fatalf("workflow did not complete")
			}
			if err := env.GetWorkflowError(); err != nil {
				t.Fatalf("parallel fan-out workflow failed: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			if thumbCalls != 1 || transcodeCalls != 1 || moderationCalls != 1 {
				t.Fatalf("calls thumb=%d transcode=%d moderation=%d, want 1 each",
					thumbCalls, transcodeCalls, moderationCalls)
			}
			if thumbInput.SkipThumbnails {
				t.Fatalf("thumbnail branch must receive SkipThumbnails=false: %+v", thumbInput)
			}
			if !transcodeInput.SkipThumbnails {
				t.Fatalf("transcode branch must receive SkipThumbnails=true: %+v", transcodeInput)
			}
			if moderationInput.VideoID != "vid_fanout" {
				t.Fatalf("unexpected moderation input: %+v", moderationInput)
			}
			if tc.checkThumbTier && (thumbInput.Tier != tc.wantTier || transcodeInput.Tier != tc.wantTier) {
				t.Fatalf("fast workflow tier not propagated: thumb=%+v transcode=%+v", thumbInput, transcodeInput)
			}
		})
	}
}

func TestVodTranscodeWorkflow_ThumbnailFailureReportsAndSkipsModeration(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.RegisterWorkflowWithOptions(biz.VodTranscodeWorkflow, workflow.RegisterOptions{
		Name: biz.VodTranscodeWorkflowName,
	})
	var mu sync.Mutex
	thumbAttempts := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) (biz.VodThumbnailOutput, error) {
		mu.Lock()
		thumbAttempts++
		mu.Unlock()
		return biz.VodThumbnailOutput{}, temporal.NewNonRetryableApplicationError(
			"thumbnail extraction failed", biz.NonRetryableTranscodeErrorType, nil,
		)
	}, activity.RegisterOptions{Name: biz.VodThumbnailActivityName})
	transcodeCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		transcodeCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.VodTranscodeActivityName})
	reportCalls := 0
	var reportInput biz.VodTranscodeFailureInput
	env.RegisterActivityWithOptions(func(_ context.Context, input biz.VodTranscodeFailureInput) error {
		mu.Lock()
		reportCalls++
		reportInput = input
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.ReportTranscodeFailedActivityName})
	moderationCalls := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ biz.VodTranscodeInput) error {
		mu.Lock()
		moderationCalls++
		mu.Unlock()
		return nil
	}, activity.RegisterOptions{Name: biz.VodModerationActivityName})

	env.ExecuteWorkflow(biz.VodTranscodeWorkflowName, biz.VodTranscodeInput{
		VideoID:      "vid_thumb_fail",
		RawObjectKey: "raw/guest/vid_thumb_fail.mp4",
	})
	if !env.IsWorkflowCompleted() {
		t.Fatalf("workflow did not complete")
	}
	err := env.GetWorkflowError()
	if err == nil || !strings.Contains(err.Error(), "thumbnail extraction failed") {
		t.Fatalf("expected thumbnail branch failure, got %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if thumbAttempts != 1 {
		t.Fatalf("thumbnail attempts = %d, want 1 (non-retryable)", thumbAttempts)
	}
	if transcodeCalls != 1 {
		t.Fatalf("transcode branch calls = %d, want 1", transcodeCalls)
	}
	if reportCalls != 1 {
		t.Fatalf("ReportTranscodeFailedActivity calls = %d, want 1", reportCalls)
	}
	if reportInput.VideoID != "vid_thumb_fail" || !strings.Contains(reportInput.ErrorMessage, "thumbnail extraction failed") {
		t.Fatalf("unexpected failure report input: %+v", reportInput)
	}
	if moderationCalls != 0 {
		t.Fatalf("moderation activity calls = %d, want 0 after thumbnail failure", moderationCalls)
	}
}

func TestVodTranscodeInput_SkipThumbnailsJSONCompatibility(t *testing.T) {
	encoded, err := json.Marshal(biz.VodTranscodeInput{
		VideoID:        "vid_skip_json",
		RawObjectKey:   "raw/x.mp4",
		SkipThumbnails: true,
	})
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}
	text := string(encoded)
	for _, key := range []string{`"SkipThumbnails":true`, `"skip_thumbnails":true`} {
		if !strings.Contains(text, key) {
			t.Fatalf("marshaled input missing %s: %s", key, text)
		}
	}
	for _, raw := range []string{
		`{"VideoID":"vid_skip_json","RawObjectKey":"raw/x.mp4","SkipThumbnails":true}`,
		`{"video_id":"vid_skip_json","raw_object_key":"raw/x.mp4","skip_thumbnails":true}`,
	} {
		var decoded biz.VodTranscodeInput
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatalf("unmarshal %s failed: %v", raw, err)
		}
		if !decoded.SkipThumbnails {
			t.Fatalf("decoded SkipThumbnails = false for %s", raw)
		}
	}
}
