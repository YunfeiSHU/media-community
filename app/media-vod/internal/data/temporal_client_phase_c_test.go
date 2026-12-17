package data

import (
	"context"
	"testing"
)

func TestTemporalWorkflowClient_DistributedDispatch(t *testing.T) {
	t.Setenv("VOD_TIERED_TRANSCODE", "false")
	t.Setenv("VOD_DISTRIBUTED_TRANSCODE", "false")
	legacySDK := &fakeSDKClient{}
	legacy := NewTemporalWorkflowClientWithClient(legacySDK, "")
	if _, err := legacy.StartVodTranscodeDAG(context.Background(), "vid_default", "raw/a.mp4", false); err != nil {
		t.Fatalf("default StartVodTranscodeDAG failed: %v", err)
	}
	if len(legacySDK.calls) != 1 || legacySDK.calls[0].workflow != VodTranscodeWorkflowName {
		t.Fatalf("default dispatch mismatch: %+v", legacySDK.calls)
	}

	t.Setenv("VOD_DISTRIBUTED_TRANSCODE", "true")
	sdk := &fakeSDKClient{}
	c := NewTemporalWorkflowClientWithClient(sdk, "")
	id, err := c.StartVodTranscodeDAG(context.Background(), "vid_dist", "raw/dist.mp4", true)
	if err != nil {
		t.Fatalf("distributed StartVodTranscodeDAG failed: %v", err)
	}
	if id != "wf-vod-vid_dist" {
		t.Fatalf("workflow id = %q, want wf-vod-vid_dist", id)
	}
	if len(sdk.calls) != 1 {
		t.Fatalf("distributed calls = %d, want 1", len(sdk.calls))
	}
	call := sdk.calls[0]
	if call.workflow != VodDistributedTranscodeWorkflowName ||
		call.options.TaskQueue != VodTranscodeTaskQueue ||
		call.input.VideoID != "vid_dist" ||
		call.input.RawObjectKey != "raw/dist.mp4" ||
		!call.input.EnableDRM {
		t.Fatalf("distributed dispatch mismatch: %+v", call)
	}

	// Distributed workflow takes precedence when both flags are enabled; the
	// tiered stage-1 tier hint is preserved in the input.
	t.Setenv("VOD_TIERED_TRANSCODE", "true")
	bothSDK := &fakeSDKClient{}
	both := NewTemporalWorkflowClientWithClient(bothSDK, "")
	if _, err := both.StartVodTranscodeDAG(context.Background(), "vid_both", "raw/both.mp4", false); err != nil {
		t.Fatalf("combined StartVodTranscodeDAG failed: %v", err)
	}
	if len(bothSDK.calls) != 1 ||
		bothSDK.calls[0].workflow != VodDistributedTranscodeWorkflowName ||
		bothSDK.calls[0].input.Tier != "fast" {
		t.Fatalf("combined dispatch mismatch: %+v", bothSDK.calls)
	}
}
