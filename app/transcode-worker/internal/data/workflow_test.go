package data

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/media-project/media-project/app/transcode-worker/internal/biz"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func TestVodFastPublishWorkflow_SetsFastTierAndInvokesTranscodeActivity(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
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
