package moderation

import (
	"context"
	"fmt"
	"os"
	"strings"

	commonv1 "github.com/media-project/media-project/api/common/v1"
)

const (
	// RiskLabelPorn marks sexually explicit visual content.
	RiskLabelPorn = "porn"
	// RiskLabelViolence marks violent/gory visual content.
	RiskLabelViolence = "violence"
	// RiskLabelAudioText marks forbidden content detected in audio ASR text.
	RiskLabelAudioText = "audio_text"
)

// MediaAuditInput aggregates all signals required to moderate a VOD asset:
// sampled video frames (paths and/or model labels) plus the ASR transcript of
// the audio track.
type MediaAuditInput struct {
	VideoID         string
	FramePaths      []string
	FrameLabels     []string
	AudioTranscript string
}

// MediaAuditResult is the aggregated moderation decision for a media asset.
type MediaAuditResult struct {
	VideoID      string
	Status       commonv1.MediaAuditStatus
	RiskLabels   []string
	MatchedWords []string
	Reason       string
}

// ContentAuditor audits complete media assets (video frames + audio transcript).
type ContentAuditor interface {
	AuditMedia(ctx context.Context, input MediaAuditInput) (MediaAuditResult, error)
}

// FrameRiskDetector inspects sampled video frames (paths and/or precomputed
// model labels) and returns any detected risk labels.
type FrameRiskDetector interface {
	DetectFrameRisks(ctx context.Context, input MediaAuditInput) ([]string, error)
}

var defaultSensitiveWords = []string{
	// Porn / sexual violence
	"porn", "pornography", "nsfw", "nude", "nudity", "explicit",
	"色情", "涉黄", "裸露", "裸体", "黄图", "强暴", "强奸",
	// Violence / gore / terrorism
	"violence", "gore", "bloody", "terrorist",
	"暴力", "血腥", "凶杀", "暴恐", "恐怖袭击",
	// Gambling / drugs / fraud
	"赌博", "博彩", "毒品", "吸毒", "诈骗", "违禁词", "敏感词",
}

// DefaultSensitiveWords returns a fresh copy of the built-in compliance
// baseline dictionary used by production moderation when no external dictionary
// service is configured.
func DefaultSensitiveWords() []string {
	out := make([]string, len(defaultSensitiveWords))
	copy(out, defaultSensitiveWords)
	return out
}

// LoadSensitiveWordsFromEnv returns DefaultSensitiveWords merged with any
// comma-separated extra terms specified in MODERATION_SENSITIVE_WORDS.
func LoadSensitiveWordsFromEnv() []string {
	words := DefaultSensitiveWords()
	extra := strings.TrimSpace(os.Getenv("MODERATION_SENSITIVE_WORDS"))
	if extra == "" {
		return words
	}
	for _, item := range strings.Split(extra, ",") {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			words = append(words, trimmed)
		}
	}
	return words
}

// RuleFrameRiskDetector is the built-in label/path keyword detector used when
// no external vision risk model is injected. It recognizes common porn and
// violence labels/keywords in English and Chinese.
type RuleFrameRiskDetector struct{}

var frameRiskKeywords = []struct {
	label    string
	keywords []string
}{
	{
		label: RiskLabelPorn,
		keywords: []string{
			"porn", "pornography", "nsfw", "nude", "nudity", "sexual", "sex",
			"adult", "explicit", "色情", "裸露", "裸体", "涉黄", "黄图",
		},
	},
	{
		label: RiskLabelViolence,
		keywords: []string{
			"violence", "violent", "gore", "blood", "bloody", "weapon",
			"kill", "murder", "fight", "暴力", "血腥", "凶杀", "恐怖", "暴恐",
		},
	},
}

// DetectFrameRisks scans frame labels and paths for porn/violence indicators.
func (RuleFrameRiskDetector) DetectFrameRisks(ctx context.Context, input MediaAuditInput) ([]string, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	risks := make([]string, 0, 2)
	candidates := make([]string, 0, len(input.FrameLabels)+len(input.FramePaths))
	candidates = append(candidates, input.FrameLabels...)
	candidates = append(candidates, input.FramePaths...)
	for _, raw := range candidates {
		normalized := strings.ToLower(strings.TrimSpace(raw))
		if normalized == "" {
			continue
		}
		for _, group := range frameRiskKeywords {
			if containsAny(normalized, group.keywords) {
				risks = appendUnique(risks, group.label)
			}
		}
	}
	return risks, nil
}

// RuleContentAuditor combines a FrameRiskDetector (defaulting to
// RuleFrameRiskDetector) with TrieFilter audio transcript moderation.
type RuleContentAuditor struct {
	filter *TrieFilter
	frames FrameRiskDetector
}

var _ ContentAuditor = (*RuleContentAuditor)(nil)

// NewRuleContentAuditor constructs a RuleContentAuditor. A nil filter defaults
// to an empty TrieFilter; an omitted or nil detector defaults to
// RuleFrameRiskDetector.
func NewRuleContentAuditor(filter *TrieFilter, detectors ...FrameRiskDetector) *RuleContentAuditor {
	if filter == nil {
		filter = NewTrieFilter(nil)
	}
	var detector FrameRiskDetector = RuleFrameRiskDetector{}
	if len(detectors) > 0 && detectors[0] != nil {
		detector = detectors[0]
	}
	return &RuleContentAuditor{filter: filter, frames: detector}
}

// AuditMedia runs frame risk detection and audio transcript recheck. Any frame
// risk or sensitive word rejects the asset; only a clean result is APPROVED.
func (a *RuleContentAuditor) AuditMedia(ctx context.Context, input MediaAuditInput) (MediaAuditResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return MediaAuditResult{}, err
	}
	result := MediaAuditResult{
		VideoID:    input.VideoID,
		RiskLabels: make([]string, 0, 2),
	}

	filter := a.filter
	if filter == nil {
		filter = NewTrieFilter(nil)
	}
	detector := a.frames
	if detector == nil {
		detector = RuleFrameRiskDetector{}
	}

	frameRisks, err := detector.DetectFrameRisks(ctx, input)
	if err != nil {
		return result, fmt.Errorf("moderation: detect frame risks: %w", err)
	}
	result.RiskLabels = appendUnique(result.RiskLabels, frameRisks...)

	if check := filter.Check(input.AudioTranscript); check.Hit {
		result.MatchedWords = append([]string(nil), check.Words...)
		result.RiskLabels = appendUnique(result.RiskLabels, RiskLabelAudioText)
	}

	if len(result.RiskLabels) > 0 || len(result.MatchedWords) > 0 {
		result.Status = commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_REJECTED
		result.Reason = buildAuditReason(result)
		return result, nil
	}
	result.Status = commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_APPROVED
	return result, nil
}

func buildAuditReason(result MediaAuditResult) string {
	parts := make([]string, 0, 2)
	if len(result.RiskLabels) > 0 {
		parts = append(parts, "risk_labels="+strings.Join(result.RiskLabels, ","))
	}
	if len(result.MatchedWords) > 0 {
		parts = append(parts, "matched_words="+strings.Join(result.MatchedWords, ","))
	}
	return strings.Join(parts, "; ")
}

func containsAny(s string, keywords []string) bool {
	for _, kw := range keywords {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func appendUnique(dst []string, values ...string) []string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		found := false
		for _, existing := range dst {
			if existing == v {
				found = true
				break
			}
		}
		if !found {
			dst = append(dst, v)
		}
	}
	return dst
}
