package biz_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	interactv1 "github.com/media-project/media-project/api/interact/v1"
	"github.com/media-project/media-project/app/interact/internal/biz"
	"github.com/media-project/media-project/pkg/config"
	"github.com/media-project/media-project/pkg/media/centrifugo"
	"github.com/media-project/media-project/pkg/moderation"
)

func TestSendDanmaku_ModerationBlocksBroadcastAutoMutesAndAudits(t *testing.T) {
	env := newTestEnv(t, nil)
	ctx := context.Background()
	const (
		roomID  = "room-mod-1"
		userUID = "viewer-mod-1"
	)
	filter := moderation.NewTrieFilter([]string{"敏感词", "Forbidden"})
	muteStore := biz.NewMemoryMuteStore()
	env.uc.WithModeration(filter, muteStore)

	chat := centrifugo.ChatChannel(roomID)

	// Clean danmaku is broadcast normally and resets consecutive violations.
	cleanResp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: userUID,
		Content: "正常的直播弹幕",
	})
	if err != nil || !cleanResp.GetAccepted() || cleanResp.GetModerated() || cleanResp.GetMessageId() == "" {
		t.Fatalf("clean danmaku failed: resp=%+v err=%v", cleanResp, err)
	}
	if got := len(env.pub.MessagesByChannel(chat)); got != 1 {
		t.Fatalf("clean danmaku broadcasts = %d, want 1", got)
	}

	// Two violations followed by a clean message must reset the consecutive count.
	for i := 0; i < 2; i++ {
		resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
			RoomId:  roomID,
			UserUid: userUID,
			Content: fmt.Sprintf("包含敏 感 词的消息-%d", i),
		})
		if err != nil {
			t.Fatalf("violation %d returned error: %v", i, err)
		}
		if resp.GetAccepted() || resp.GetThrottled() || !resp.GetModerated() || resp.GetMessageId() != "" {
			t.Fatalf("violation %d must be moderated and dropped without broadcast: %+v", i, resp)
		}
	}
	if got := muteStore.State(userUID).ViolationCount; got != 2 {
		t.Fatalf("violation count = %d, want 2", got)
	}
	if got := len(env.pub.MessagesByChannel(chat)); got != 1 {
		t.Fatalf("violating danmaku leaked to broadcast: %d messages", got)
	}

	// A clean accepted message resets the consecutive violation counter.
	cleanAgain, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: userUID,
		Content: "clean message",
	})
	if err != nil || !cleanAgain.GetAccepted() {
		t.Fatalf("clean reset message failed: resp=%+v err=%v", cleanAgain, err)
	}
	if got := muteStore.State(userUID).ViolationCount; got != 0 {
		t.Fatalf("violation count after clean message = %d, want 0", got)
	}

	// Three consecutive violations trigger an automatic mute.
	for i := 0; i < 3; i++ {
		content := "FORBIDDEN content"
		if i == 1 {
			content = "for b i d d e n"
		}
		resp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
			RoomId:  roomID,
			UserUid: userUID,
			Content: content,
		})
		if err != nil || resp.GetAccepted() || !resp.GetModerated() {
			t.Fatalf("consecutive violation %d failed: resp=%+v err=%v", i, resp, err)
		}
	}
	state := muteStore.State(userUID)
	if state.ViolationCount != biz.DefaultViolationMuteThreshold {
		t.Fatalf("violation count = %d, want %d", state.ViolationCount, biz.DefaultViolationMuteThreshold)
	}
	muted, until, err := muteStore.MuteStatus(ctx, userUID, time.Now())
	if err != nil || !muted {
		t.Fatalf("user should be muted after %d violations: muted=%v until=%v err=%v", biz.DefaultViolationMuteThreshold, muted, until, err)
	}
	if until.Before(time.Now().Add(biz.DefaultMuteDuration - time.Minute)) {
		t.Fatalf("mute expiry %v is too early", time.Until(until))
	}

	// Subsequent clean messages from a muted user are dropped as moderated.
	before := len(env.pub.MessagesByChannel(chat))
	mutedResp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: userUID,
		Content: "muted user trying to speak",
	})
	if err != nil {
		t.Fatalf("muted danmaku returned error: %v", err)
	}
	if mutedResp.GetAccepted() || mutedResp.GetThrottled() || !mutedResp.GetModerated() || mutedResp.GetMessageId() != "" {
		t.Fatalf("muted user danmaku must be moderated: %+v", mutedResp)
	}
	if got := len(env.pub.MessagesByChannel(chat)); got != before {
		t.Fatalf("muted danmaku must not broadcast: before=%d after=%d", before, got)
	}

	// Another user in the same room is unaffected.
	otherResp, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: "viewer-mod-other",
		Content: "normal other user",
	})
	if err != nil || !otherResp.GetAccepted() {
		t.Fatalf("other user danmaku failed: resp=%+v err=%v", otherResp, err)
	}

	// Verify audit events include blocked-message and user-mute records.
	events := env.uc.ModerationEvents()
	blockedEvents := 0
	mutedEvents := 0
	for _, event := range events {
		switch event.Action {
		case biz.ModerationActionBlocked:
			blockedEvents++
			if event.TargetType != biz.ModerationTargetDanmaku || event.RoomID != roomID || event.UserUID != userUID {
				t.Fatalf("unexpected blocked event: %+v", event)
			}
			if event.Reason == "" {
				t.Fatalf("blocked event missing reason: %+v", event)
			}
		case biz.ModerationActionMuted:
			mutedEvents++
			if event.TargetType != biz.ModerationTargetUser || event.TargetID != userUID || event.MutedUntilUnixMs <= 0 {
				t.Fatalf("unexpected mute event: %+v", event)
			}
			if len(event.MatchedWords) == 0 {
				t.Fatalf("mute event missing matched words: %+v", event)
			}
		}
	}
	if blockedEvents != 6 {
		t.Fatalf("blocked audit events = %d, want 6", blockedEvents)
	}
	if mutedEvents != 1 {
		t.Fatalf("mute audit events = %d, want 1", mutedEvents)
	}
}

func TestSendDanmaku_ModerationRunsBeforeRateLimitAndBroadcast(t *testing.T) {
	hotCfg := config.NewHotConfigStore()
	env := newTestEnv(t, hotCfg)
	ctx := context.Background()
	if err := hotCfg.UpdateJSON(biz.PolicyConfigKey, map[string]any{
		"danmaku_max_per_sec": 1,
	}); err != nil {
		t.Fatalf("update quota failed: %v", err)
	}
	filter := moderation.NewTrieFilter([]string{"badword"})
	env.uc.WithModeration(filter, biz.NewMemoryMuteStore())

	const (
		roomID  = "room-order"
		userUID = "viewer-order"
	)
	// Consume the single token with a clean message.
	first, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: userUID,
		Content: "allowed",
	})
	if err != nil || !first.GetAccepted() {
		t.Fatalf("first danmaku failed: resp=%+v err=%v", first, err)
	}
	// The quota is exhausted, but moderation must run before rate limiting so a
	// violating message is reported as moderated (not throttled) and dropped.
	second, err := env.uc.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  roomID,
		UserUid: userUID,
		Content: "b a d w o r d",
	})
	if err != nil || second.GetAccepted() || second.GetThrottled() || !second.GetModerated() {
		t.Fatalf("violating message must be moderated before throttle: resp=%+v err=%v", second, err)
	}
	if got := len(env.pub.MessagesByChannel(centrifugo.ChatChannel(roomID))); got != 1 {
		t.Fatalf("broadcasts = %d, want 1", got)
	}

	// Custom audit sink receives blocked events.
	events := env.uc.ModerationEvents()
	if len(events) == 0 {
		t.Fatalf("expected moderation audit events")
	}
	found := false
	for _, event := range events {
		if event.Action == biz.ModerationActionBlocked && strings.Contains(event.Reason, "badword") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected blocked event mentioning badword, got %+v", events)
	}
}
