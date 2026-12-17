package moderation_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	"github.com/media-project/media-project/pkg/moderation"
)

func TestTrieFilter_ChineseEnglishCaseAndObfuscation(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"敏感词", "BadWord", "违禁"})
	if got := filter.WordCount(); got != 3 {
		t.Fatalf("WordCount() = %d, want 3", got)
	}

	tests := []struct {
		name     string
		text     string
		wantHit  bool
		wantWord string
	}{
		{name: "clean Chinese", text: "这是一段正常的聊天内容", wantHit: false},
		{name: "plain Chinese", text: "这里包含敏感词哦", wantHit: true, wantWord: "敏感词"},
		{name: "spaced Chinese", text: "敏 感 词", wantHit: true, wantWord: "敏感词"},
		{name: "symbol Chinese", text: "敏*感_词", wantHit: true, wantWord: "敏感词"},
		{name: "case insensitive", text: "hello BADWORD world", wantHit: true, wantWord: "BadWord"},
		{name: "whitespace English", text: "this is b a d w o r d", wantHit: true, wantWord: "BadWord"},
		{name: "symbol English", text: "b.a-d_w.o.r.d", wantHit: true, wantWord: "BadWord"},
		{name: "zero width", text: "敏\u200b感\u200d词", wantHit: true, wantWord: "敏感词"},
		{name: "clean English", text: "totally normal message", wantHit: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result := filter.Check(tc.text)
			if result.Hit != tc.wantHit || result.Matched != tc.wantHit {
				t.Fatalf("Check(%q) hit=%v matched=%v, want %v", tc.text, result.Hit, result.Matched, tc.wantHit)
			}
			if tc.wantHit {
				if result.Risk != moderation.RiskHigh {
					t.Fatalf("Check(%q) risk=%q, want %q", tc.text, result.Risk, moderation.RiskHigh)
				}
				found := false
				for _, w := range result.Words {
					if w == tc.wantWord {
						found = true
					}
				}
				if !found {
					t.Fatalf("Check(%q) words=%v, want containing %q", tc.text, result.Words, tc.wantWord)
				}
			} else {
				if result.Risk != moderation.RiskNone {
					t.Fatalf("Check(%q) risk=%q, want %q", tc.text, result.Risk, moderation.RiskNone)
				}
				if len(result.Words) != 0 {
					t.Fatalf("Check(%q) words=%v, want empty", tc.text, result.Words)
				}
			}
		})
	}

	if !filter.Contains("BAD WORD") {
		t.Fatalf("Contains should match case/whitespace folded word")
	}
	if got := filter.FindAll("敏感词 和 bad word"); len(got) != 2 {
		t.Fatalf("FindAll = %v, want 2 unique words", got)
	}
}

func TestTrieFilter_Replace(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"敏感词", "bad"})
	got := filter.Replace("这是敏 感 词，还有 b*a*d 内容", "*")
	want := "这是***，还有 *** 内容"
	if got != want {
		t.Fatalf("Replace = %q, want %q", got, want)
	}
	clean := "正常内容"
	if got := filter.Replace(clean, "*"); got != clean {
		t.Fatalf("Replace clean = %q, want %q", got, clean)
	}
	if got := filter.Replace("敏感词", ""); got != "" {
		t.Fatalf("Replace with empty replacement = %q, want empty", got)
	}
	if got := filter.Replace("敏感词", "[blocked]"); got != "[blocked]" {
		t.Fatalf("Replace multi-rune = %q, want [blocked]", got)
	}
}

func TestTrieFilter_ReplaceWordsHotSwapConcurrent(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"旧词库"})
	if !filter.Contains("旧词库") || filter.Contains("新词库") {
		t.Fatalf("unexpected initial dictionary state")
	}

	var readers sync.WaitGroup
	stop := make(chan struct{})

	// Concurrent readers continuously check while writers hot-swap dictionaries.
	for i := 0; i < 8; i++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = filter.Check("这是一段旧词库和新词库混合的文本")
					_ = filter.Contains("badword")
					if filter.WordCount() < 0 {
						t.Errorf("negative word count")
						return
					}
				}
			}
		}()
	}
	var writers sync.WaitGroup
	for i := 0; i < 4; i++ {
		writers.Add(1)
		go func(idx int) {
			defer writers.Done()
			for j := 0; j < 100; j++ {
				if (idx+j)%2 == 0 {
					filter.ReplaceWords([]string{"新词库", "BadWord"})
				} else {
					filter.ReplaceWords([]string{"旧词库"})
				}
			}
		}(i)
	}
	writers.Wait()
	close(stop)
	readers.Wait()
}

func TestTrieFilter_HotSwapAfterWriters(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"alpha"})
	if !filter.Contains("ALPHA") {
		t.Fatalf("expected alpha to match")
	}
	filter.ReplaceWords([]string{"beta", "伽马"})
	if filter.Contains("alpha") {
		t.Fatalf("old dictionary must be replaced")
	}
	if !filter.Contains("BETA") || !filter.Contains("伽 马") {
		t.Fatalf("new dictionary not active")
	}
	if filter.WordCount() != 2 {
		t.Fatalf("WordCount = %d, want 2", filter.WordCount())
	}
	filter.ReplaceWords(nil)
	if filter.Contains("beta") || filter.WordCount() != 0 {
		t.Fatalf("empty dictionary should clear filter")
	}
}

type stubFrameDetector struct {
	labels []string
	err    error
	calls  int
}

func (s *stubFrameDetector) DetectFrameRisks(_ context.Context, _ moderation.MediaAuditInput) ([]string, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return append([]string(nil), s.labels...), nil
}

func TestRuleContentAuditor_CombinedVideoAndAudio(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"违禁词", "forbidden"})
	auditor := moderation.NewRuleContentAuditor(filter)

	approved, err := auditor.AuditMedia(context.Background(), moderation.MediaAuditInput{
		VideoID:         "vid-clean",
		FrameLabels:     []string{"safe", "normal"},
		FramePaths:      []string{"/frames/0001.jpg"},
		AudioTranscript: "欢迎大家观看本次技术分享",
	})
	if err != nil {
		t.Fatalf("AuditMedia clean failed: %v", err)
	}
	if approved.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED {
		t.Fatalf("clean status = %v, want APPROVED", approved.Status)
	}
	if len(approved.RiskLabels) != 0 || len(approved.MatchedWords) != 0 {
		t.Fatalf("clean result has risks: %+v", approved)
	}

	frameRejected, err := auditor.AuditMedia(context.Background(), moderation.MediaAuditInput{
		VideoID:         "vid-frame",
		FrameLabels:     []string{"nsfw", "violence"},
		AudioTranscript: "正常音频文本",
	})
	if err != nil {
		t.Fatalf("AuditMedia frame failed: %v", err)
	}
	if frameRejected.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("frame risk status = %v, want REJECTED", frameRejected.Status)
	}
	if !containsString(frameRejected.RiskLabels, moderation.RiskLabelPorn) ||
		!containsString(frameRejected.RiskLabels, moderation.RiskLabelViolence) {
		t.Fatalf("frame risk labels = %v, want porn+violence", frameRejected.RiskLabels)
	}

	audioRejected, err := auditor.AuditMedia(context.Background(), moderation.MediaAuditInput{
		VideoID:         "vid-audio",
		FrameLabels:     []string{"safe"},
		AudioTranscript: "这段音频包含违 禁 词和 FORBIDDEN 内容",
	})
	if err != nil {
		t.Fatalf("AuditMedia audio failed: %v", err)
	}
	if audioRejected.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("audio risk status = %v, want REJECTED", audioRejected.Status)
	}
	if !containsString(audioRejected.RiskLabels, moderation.RiskLabelAudioText) {
		t.Fatalf("audio risk labels = %v, want audio_text", audioRejected.RiskLabels)
	}
	if len(audioRejected.MatchedWords) != 2 {
		t.Fatalf("audio matched words = %v, want 2", audioRejected.MatchedWords)
	}
	if !strings.Contains(audioRejected.Reason, "违禁词") || !strings.Contains(audioRejected.Reason, "forbidden") {
		t.Fatalf("reason = %q, want matched words", audioRejected.Reason)
	}
}

func TestRuleContentAuditor_CustomDetectorAndErrors(t *testing.T) {
	filter := moderation.NewTrieFilter([]string{"bad"})
	detector := &stubFrameDetector{labels: []string{"porn", "porn"}}
	auditor := moderation.NewRuleContentAuditor(filter, detector)

	result, err := auditor.AuditMedia(context.Background(), moderation.MediaAuditInput{VideoID: "vid-custom"})
	if err != nil {
		t.Fatalf("AuditMedia custom failed: %v", err)
	}
	if detector.calls != 1 {
		t.Fatalf("detector calls = %d, want 1", detector.calls)
	}
	if result.Status != commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED {
		t.Fatalf("status = %v, want REJECTED", result.Status)
	}
	if len(result.RiskLabels) != 1 || result.RiskLabels[0] != "porn" {
		t.Fatalf("risk labels = %v, want deduplicated [porn]", result.RiskLabels)
	}

	failing := &stubFrameDetector{err: errors.New("vision service down")}
	failingAuditor := moderation.NewRuleContentAuditor(filter, failing)
	if _, err := failingAuditor.AuditMedia(context.Background(), moderation.MediaAuditInput{VideoID: "vid-err"}); err == nil {
		t.Fatalf("expected detector error to propagate")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := auditor.AuditMedia(ctx, moderation.MediaAuditInput{VideoID: "vid-cancel"}); err == nil {
		t.Fatalf("expected canceled context error")
	}
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func BenchmarkTrieFilterCheck(b *testing.B) {
	filter := moderation.NewTrieFilter([]string{"敏感词", "badword", "违禁词", "violence"})
	text := "这是一段很长的正常直播弹幕内容，里面包含一些 b a d w o r d 干扰写法以及正常文本"
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = filter.Check(text)
	}
}
