package biz

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	"github.com/media-project/media-project/pkg/media/srs"
)

const (
	defaultLiveHLSPublicPrefix = "/srs-live"
	liveMasterProbeTimeout     = 800 * time.Millisecond
	liveMasterEnsureTimeout    = 800 * time.Millisecond

	liveOriginFallbackWidth       = 1920
	liveOriginFallbackHeight      = 1080
	liveAudioOverheadKbps         = 128
	liveDefaultOriginBandwidth    = 5000000
	liveDefault720Bandwidth       = 2628000
	liveDefault480Bandwidth       = 1128000
	liveDefault360Bandwidth       = 728000
	liveDefaultFallbackBandwidth  = 500000
	liveH264OriginCodecs          = "avc1.640028,mp4a.40.2"
	liveH264720Codecs             = "avc1.4d401f,mp4a.40.2"
	liveH264480Codecs             = "avc1.4d401f,mp4a.40.2"
	liveH264SDCodecs              = "avc1.4d401e,mp4a.40.2"
	liveH265Codecs                = "hvc1.1.6.L93.B0,mp4a.40.2"
	liveMasterPlaylistHeader      = "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-INDEPENDENT-SEGMENTS\n"
	liveDefaultApp                = "live"
	liveDefaultCodecName          = "H264"
	liveOriginQuality             = "origin"
	liveOriginPlaylistPathPattern = "/%s/%s.m3u8"
)

// LiveStreamProber queries SRS for currently active streams.
type LiveStreamProber interface {
	ListActiveStreams(ctx context.Context) ([]srs.StreamInfo, error)
}

// LiveABREnsureResult is the explicit on-demand ABR ensure response returned
// by POST /api/v1/live/rooms/{room_id}/abr/ensure.
type LiveABREnsureResult struct {
	Mode              string                   `json:"mode"`
	TranscodingActive bool                     `json:"transcodingActive"`
	SrsApp            string                   `json:"srsApp"`
	MasterStream      string                   `json:"masterStream"`
	ReadyQualities    []string                 `json:"readyQualities"`
	Profiles          []*commonv1.MediaProfile `json:"profiles"`
}

// LiveMasterVariant describes one RFC-8216 EXT-X-STREAM-INF variant.
type LiveMasterVariant struct {
	Name      string
	URI       string
	Bandwidth int
	Width     int
	Height    int
	Codecs    string
}

// WithLiveStreamProber attaches an optional SRS active-stream prober.
func (uc *BffUsecase) WithLiveStreamProber(prober LiveStreamProber) *BffUsecase {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	uc.liveProber = prober
	return uc
}

// WithLiveHLSPublicPrefix overrides the same-origin HLS public path prefix.
func (uc *BffUsecase) WithLiveHLSPublicPrefix(prefix string) *BffUsecase {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	uc.liveHLSPublicPrefix = normalizeLiveHLSPublicPrefix(prefix)
	return uc
}

func liveHLSPublicPrefixFromEnv() string {
	return normalizeLiveHLSPublicPrefix(os.Getenv("LIVE_HLS_PUBLIC_PREFIX"))
}

func normalizeLiveHLSPublicPrefix(prefix string) string {
	p := strings.TrimSpace(prefix)
	if p == "" {
		return defaultLiveHLSPublicPrefix
	}
	p = strings.TrimRight(p, "/")
	if p == "" {
		return defaultLiveHLSPublicPrefix
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
		return p
	}
	return "/" + p
}

func (uc *BffUsecase) liveProberValue() LiveStreamProber {
	uc.mu.RLock()
	defer uc.mu.RUnlock()
	return uc.liveProber
}

func (uc *BffUsecase) liveHLSPublicPrefixValue() string {
	uc.mu.RLock()
	defer uc.mu.RUnlock()
	if uc.liveHLSPublicPrefix == "" {
		return defaultLiveHLSPublicPrefix
	}
	return uc.liveHLSPublicPrefix
}

func liveRoomAppStream(room *livev1.LiveRoom) (string, string) {
	app := liveDefaultApp
	stream := ""
	if room != nil {
		if v := strings.TrimSpace(room.GetSrsApp()); v != "" {
			app = v
		}
		if v := strings.TrimSpace(room.GetSrsStream()); v != "" {
			stream = v
		} else {
			stream = strings.TrimSpace(room.GetRoomId())
		}
	}
	return app, stream
}

func resolveLiveAppStream(room *livev1.LiveRoom, abrResp *livev1.EnsureLiveABRResponse, fallbackRoomID string) (string, string) {
	app, stream := liveRoomAppStream(room)
	if strings.TrimSpace(room.GetSrsApp()) == "" && abrResp != nil {
		if v := strings.TrimSpace(abrResp.GetSrsApp()); v != "" {
			app = v
		}
	}
	if strings.TrimSpace(room.GetSrsStream()) == "" && abrResp != nil {
		if v := strings.TrimSpace(abrResp.GetMasterStream()); v != "" {
			stream = v
		}
	}
	if stream == "" {
		stream = strings.TrimSpace(fallbackRoomID)
	}
	return app, stream
}

func defaultLiveOriginProfile(room *livev1.LiveRoom) *commonv1.MediaProfile {
	app, stream := liveRoomAppStream(room)
	return &commonv1.MediaProfile{
		Quality:      liveOriginQuality,
		Width:        liveOriginFallbackWidth,
		Height:       liveOriginFallbackHeight,
		Codec:        commonv1.VideoCodec_VIDEO_CODEC_H264,
		PlaylistPath: fmt.Sprintf(liveOriginPlaylistPathPattern, app, stream),
	}
}

type liveAvailableRung struct {
	quality     string
	width       int32
	height      int32
	bitrateKbps int32
}

var liveAvailableABRLadder = []liveAvailableRung{
	{quality: "720p", width: 1280, height: 720, bitrateKbps: 2500},
	{quality: "480p", width: 854, height: 480, bitrateKbps: 1000},
	{quality: "360p", width: 640, height: 360, bitrateKbps: 600},
}

func liveAvailableRungsForHeight(srcHeight int32) []liveAvailableRung {
	var start int
	switch {
	case srcHeight >= 1080:
		start = 0
	case srcHeight >= 720:
		start = 1
	case srcHeight >= 480:
		start = 2
	default:
		return nil
	}
	return append([]liveAvailableRung(nil), liveAvailableABRLadder[start:]...)
}

func findLiveOriginStream(streams []srs.StreamInfo, app, stream string) *srs.StreamInfo {
	var fallback *srs.StreamInfo
	for i := range streams {
		info := &streams[i]
		if strings.TrimSpace(info.Name) != stream {
			continue
		}
		if info.App != "" && app != "" && info.App != app {
			continue
		}
		if fallback == nil {
			fallback = info
		}
		if info.Active {
			return info
		}
	}
	return fallback
}

func liveProfileCodec(raw string) commonv1.VideoCodec {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "H265", "HEVC":
		return commonv1.VideoCodec_VIDEO_CODEC_H265
	default:
		return commonv1.VideoCodec_VIDEO_CODEC_H264
	}
}

// buildLiveAvailableABRProfiles is a read-only capability advertisement: it
// derives the downward-only ladder from the probed origin stream and never
// triggers transcoding.
func buildLiveAvailableABRProfiles(app, stream string, streams []srs.StreamInfo) []*commonv1.MediaProfile {
	if app == "" {
		app = liveDefaultApp
	}
	width := int32(liveOriginFallbackWidth)
	height := int32(liveOriginFallbackHeight)
	bitrate := int32(0)
	codec := commonv1.VideoCodec_VIDEO_CODEC_H264
	if origin := findLiveOriginStream(streams, app, stream); origin != nil {
		if origin.Width > 0 {
			width = origin.Width
		}
		if origin.Height > 0 {
			height = origin.Height
		}
		bitrate = origin.BitrateKbps
		codec = liveProfileCodec(origin.VideoCodec)
	}
	profiles := make([]*commonv1.MediaProfile, 0, 1+len(liveAvailableABRLadder))
	profiles = append(profiles, &commonv1.MediaProfile{
		Quality:      liveOriginQuality,
		Width:        width,
		Height:       height,
		BitrateKbps:  bitrate,
		Codec:        codec,
		PlaylistPath: fmt.Sprintf(liveOriginPlaylistPathPattern, app, stream),
	})
	for _, rung := range liveAvailableRungsForHeight(height) {
		profiles = append(profiles, &commonv1.MediaProfile{
			Quality:      rung.quality,
			Width:        rung.width,
			Height:       rung.height,
			BitrateKbps:  rung.bitrateKbps,
			Codec:        commonv1.VideoCodec_VIDEO_CODEC_H264,
			PlaylistPath: fmt.Sprintf("/%s/%s_%s.m3u8", app, stream, rung.quality),
		})
	}
	return profiles
}

func (uc *BffUsecase) readonlyLiveABRProfiles(ctx context.Context, room *livev1.LiveRoom) []*commonv1.MediaProfile {
	app, stream := liveRoomAppStream(room)
	var streams []srs.StreamInfo
	if prober := uc.liveProberValue(); prober != nil {
		if probed, err := probeActiveStreams(ctx, prober); err == nil {
			streams = probed
		}
	}
	return buildLiveAvailableABRProfiles(app, stream, streams)
}

func liveReadyDerivedQualities(streams []srs.StreamInfo, app, stream string) []string {
	stream = strings.TrimSpace(stream)
	app = strings.TrimSpace(app)
	if stream == "" {
		return []string{}
	}
	hasActiveFlag := false
	for i := range streams {
		if streams[i].Active {
			hasActiveFlag = true
			break
		}
	}
	active := make(map[string]bool)
	for i := range streams {
		info := streams[i]
		if info.App != "" && app != "" && info.App != app {
			continue
		}
		if !info.Active && hasActiveFlag {
			continue
		}
		name := strings.TrimSpace(info.Name)
		if name == "" || name == stream {
			continue
		}
		base, quality, ok := srs.ParseDerivedStreamName(name)
		if !ok || base != stream {
			continue
		}
		switch quality {
		case "720p", "480p", "360p":
			active[quality] = true
		}
	}
	ready := make([]string, 0, 3)
	for _, quality := range []string{"720p", "480p", "360p"} {
		if active[quality] {
			ready = append(ready, quality)
		}
	}
	return ready
}

func ensureLiveABRSafe(ctx context.Context, client livev1.LiveServiceClient, roomID string) (resp *livev1.EnsureLiveABRResponse, err error) {
	if client == nil {
		return nil, fmt.Errorf("live service is not configured")
	}
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = fmt.Errorf("ensure live abr panicked: %v", r)
		}
	}()
	return client.EnsureLiveABR(ctx, &livev1.EnsureLiveABRRequest{RoomId: roomID})
}

func probeActiveStreams(ctx context.Context, prober LiveStreamProber) ([]srs.StreamInfo, error) {
	if prober == nil {
		return nil, fmt.Errorf("live stream prober is not configured")
	}
	pctx, cancel := context.WithTimeout(ctx, liveMasterProbeTimeout)
	defer cancel()

	type probeResult struct {
		streams []srs.StreamInfo
		err     error
	}
	ch := make(chan probeResult, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				ch <- probeResult{err: fmt.Errorf("live stream prober panicked: %v", r)}
			}
		}()
		streams, err := prober.ListActiveStreams(pctx)
		ch <- probeResult{streams: streams, err: err}
	}()

	select {
	case res := <-ch:
		return res.streams, res.err
	case <-pctx.Done():
		return nil, pctx.Err()
	}
}

// BuildLiveMasterPlaylist validates the room, triggers/renews ABR transcoding and
// renders a dynamic RFC-8216 master playlist based on SRS active streams.
func (uc *BffUsecase) BuildLiveMasterPlaylist(ctx context.Context, roomID string) (string, error) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return "", commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	if uc.clients.Live == nil {
		return "", commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}

	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()

	roomResp, err := uc.clients.Live.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: roomID})
	if err != nil {
		return "", err
	}
	room := roomResp.GetRoom()
	if room == nil {
		return "", commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return "", commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}

	var abrResp *livev1.EnsureLiveABRResponse
	ensureCtx, ensureCancel := context.WithTimeout(ctx, liveMasterEnsureTimeout)
	resp, ensureErr := ensureLiveABRSafe(ensureCtx, uc.clients.Live, roomID)
	ensureCancel()
	if ensureErr == nil {
		abrResp = resp
	}

	app, stream := resolveLiveAppStream(room, abrResp, roomID)
	var streams []srs.StreamInfo
	if prober := uc.liveProberValue(); prober != nil {
		streams, _ = probeActiveStreams(ctx, prober)
	}
	variants := buildLiveMasterVariants(streams, app, stream, uc.liveHLSPublicPrefixValue(), abrResp)
	return RenderLiveMasterPlaylist(variants), nil
}

// EnsureLiveABR explicitly starts or renews on-demand ABR transcoding for a
// live room after validating the room, then reports which derived renditions
// are currently active in SRS.
func (uc *BffUsecase) EnsureLiveABR(ctx context.Context, roomID string) (*LiveABREnsureResult, error) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}

	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()

	roomResp, err := uc.clients.Live.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: roomID})
	if err != nil {
		return nil, err
	}
	room := roomResp.GetRoom()
	if room == nil {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", roomID)
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}

	ensureCtx, ensureCancel := context.WithTimeout(ctx, liveMasterEnsureTimeout)
	abrResp, ensureErr := ensureLiveABRSafe(ensureCtx, uc.clients.Live, roomID)
	ensureCancel()
	if ensureErr != nil {
		return nil, ensureErr
	}
	if abrResp == nil {
		abrResp = &livev1.EnsureLiveABRResponse{}
	}

	app, stream := resolveLiveAppStream(room, abrResp, roomID)
	var streams []srs.StreamInfo
	if prober := uc.liveProberValue(); prober != nil {
		streams, _ = probeActiveStreams(ctx, prober)
	}
	if strings.TrimSpace(abrResp.GetSrsApp()) != "" {
		app = strings.TrimSpace(abrResp.GetSrsApp())
	}
	if strings.TrimSpace(abrResp.GetMasterStream()) != "" {
		stream = strings.TrimSpace(abrResp.GetMasterStream())
	}
	profiles := abrResp.GetProfiles()
	if len(profiles) == 0 {
		profiles = buildLiveAvailableABRProfiles(app, stream, streams)
	}
	return &LiveABREnsureResult{
		Mode:              abrResp.GetMode(),
		TranscodingActive: abrResp.GetTranscodingActive(),
		SrsApp:            app,
		MasterStream:      stream,
		ReadyQualities:    liveReadyDerivedQualities(streams, app, stream),
		Profiles:          profiles,
	}, nil
}

func buildLiveMasterVariants(streams []srs.StreamInfo, app, stream, prefix string, abrResp *livev1.EnsureLiveABRResponse) []LiveMasterVariant {
	var originStream *srs.StreamInfo
	derived := make(map[string]srs.StreamInfo)
	hasActiveFlag := false
	for i := range streams {
		if streams[i].Active {
			hasActiveFlag = true
			break
		}
	}
	for i := range streams {
		s := &streams[i]
		if s.App != "" && s.App != app {
			continue
		}
		if !s.Active && hasActiveFlag {
			continue
		}
		if s.Name == stream {
			originStream = s
			continue
		}
		base, quality, ok := srs.ParseDerivedStreamName(s.Name)
		if ok && base == stream {
			derived[quality] = *s
		}
	}

	originWidth, originHeight := liveOriginFallbackWidth, liveOriginFallbackHeight
	originBitrateKbps := 0
	originCodecName := liveDefaultCodecName
	if profile := findLiveABRProfile(abrResp, liveOriginQuality); profile != nil {
		if profile.GetWidth() > 0 {
			originWidth = int(profile.GetWidth())
		}
		if profile.GetHeight() > 0 {
			originHeight = int(profile.GetHeight())
		}
		if profile.GetBitrateKbps() > 0 {
			originBitrateKbps = int(profile.GetBitrateKbps())
		}
		if profile.GetCodec() == commonv1.VideoCodec_VIDEO_CODEC_H265 {
			originCodecName = "H265"
		}
	}
	if originStream != nil {
		if originStream.Width > 0 {
			originWidth = int(originStream.Width)
		}
		if originStream.Height > 0 {
			originHeight = int(originStream.Height)
		}
		if originStream.BitrateKbps > 0 {
			originBitrateKbps = int(originStream.BitrateKbps)
		}
		if strings.TrimSpace(originStream.VideoCodec) != "" {
			originCodecName = originStream.VideoCodec
		}
	}

	variants := make([]LiveMasterVariant, 0, 1+len(derived))
	variants = append(variants, LiveMasterVariant{
		Name:      liveOriginQuality,
		URI:       fmt.Sprintf("%s/%s/%s.m3u8", prefix, app, stream),
		Bandwidth: liveVariantBandwidth(liveOriginQuality, originWidth, originHeight, originBitrateKbps, true),
		Width:     originWidth,
		Height:    originHeight,
		Codecs:    liveVariantCodecs(liveOriginQuality, originCodecName),
	})

	for _, quality := range []string{"720p", "480p", "360p"} {
		info, ok := derived[quality]
		if !ok {
			continue
		}
		width, height := defaultLiveResolution(quality)
		if info.Width > 0 {
			width = int(info.Width)
		}
		if info.Height > 0 {
			height = int(info.Height)
		}
		bitrateKbps := int(info.BitrateKbps)
		if bitrateKbps <= 0 {
			bitrateKbps = defaultLiveBitrateKbps(quality)
		}
		codecName := strings.TrimSpace(info.VideoCodec)
		if codecName == "" {
			codecName = liveDefaultCodecName
		}
		streamName := info.Name
		if streamName == "" {
			streamName = stream + "_" + quality
		}
		variants = append(variants, LiveMasterVariant{
			Name:      quality,
			URI:       fmt.Sprintf("%s/%s/%s.m3u8", prefix, app, streamName),
			Bandwidth: liveVariantBandwidth(quality, width, height, bitrateKbps, false),
			Width:     width,
			Height:    height,
			Codecs:    liveVariantCodecs(quality, codecName),
		})
	}
	return variants
}

func findLiveABRProfile(resp *livev1.EnsureLiveABRResponse, quality string) *commonv1.MediaProfile {
	if resp == nil {
		return nil
	}
	for _, profile := range resp.GetProfiles() {
		if profile != nil && strings.EqualFold(profile.GetQuality(), quality) {
			return profile
		}
	}
	return nil
}

func defaultLiveResolution(quality string) (int, int) {
	switch strings.ToLower(quality) {
	case "720p":
		return 1280, 720
	case "480p":
		return 854, 480
	case "360p":
		return 640, 360
	default:
		return liveOriginFallbackWidth, liveOriginFallbackHeight
	}
}

func defaultLiveBitrateKbps(quality string) int {
	switch strings.ToLower(quality) {
	case "720p":
		return 2500
	case "480p":
		return 1000
	case "360p":
		return 600
	default:
		return 0
	}
}

func liveVariantBandwidth(quality string, width, height, bitrateKbps int, isOrigin bool) int {
	if isOrigin {
		if bitrateKbps > 0 {
			return bitrateKbps * 1000
		}
		return defaultLiveBandwidth(quality, width, height)
	}
	if bitrateKbps > 0 {
		return (bitrateKbps + liveAudioOverheadKbps) * 1000
	}
	return defaultLiveBandwidth(quality, width, height)
}

func defaultLiveBandwidth(quality string, width, height int) int {
	switch strings.ToLower(quality) {
	case "720p":
		return liveDefault720Bandwidth
	case "480p":
		return liveDefault480Bandwidth
	case "360p":
		return liveDefault360Bandwidth
	}
	switch {
	case height >= 1080:
		return liveDefaultOriginBandwidth
	case height >= 720:
		return liveDefault720Bandwidth
	case height >= 480:
		return liveDefault480Bandwidth
	case height >= 360:
		return liveDefault360Bandwidth
	case width > 0 && height > 0:
		return width * height * 2
	default:
		return liveDefaultFallbackBandwidth
	}
}

func liveVariantCodecs(quality, videoCodec string) string {
	codec := strings.ToUpper(strings.TrimSpace(videoCodec))
	isH265 := codec == "H265" || codec == "HEVC"
	if isH265 {
		return liveH265Codecs
	}
	if strings.EqualFold(quality, liveOriginQuality) {
		return liveH264OriginCodecs
	}
	if strings.EqualFold(quality, "720p") {
		return liveH264720Codecs
	}
	if strings.EqualFold(quality, "480p") {
		return liveH264480Codecs
	}
	return liveH264SDCodecs
}

// RenderLiveMasterPlaylist renders variants sorted by bandwidth descending.
func RenderLiveMasterPlaylist(variants []LiveMasterVariant) string {
	sorted := make([]LiveMasterVariant, len(variants))
	copy(sorted, variants)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Bandwidth != sorted[j].Bandwidth {
			return sorted[i].Bandwidth > sorted[j].Bandwidth
		}
		if sorted[i].Height != sorted[j].Height {
			return sorted[i].Height > sorted[j].Height
		}
		return sorted[i].Name < sorted[j].Name
	})

	var b strings.Builder
	b.WriteString(liveMasterPlaylistHeader)
	for _, variant := range sorted {
		bandwidth := variant.Bandwidth
		if bandwidth <= 0 {
			bandwidth = defaultLiveBandwidth(variant.Name, variant.Width, variant.Height)
		}
		codecs := strings.TrimSpace(variant.Codecs)
		if codecs == "" {
			codecs = liveVariantCodecs(variant.Name, liveDefaultCodecName)
		}
		name := strings.TrimSpace(variant.Name)
		if name == "" {
			name = liveOriginQuality
		}
		name = strings.ReplaceAll(name, `"`, "'")
		fmt.Fprintf(&b, "#EXT-X-STREAM-INF:BANDWIDTH=%d", bandwidth)
		if variant.Width > 0 && variant.Height > 0 {
			fmt.Fprintf(&b, ",RESOLUTION=%dx%d", variant.Width, variant.Height)
		}
		fmt.Fprintf(&b, ",CODECS=\"%s\",NAME=\"%s\"\n", codecs, name)
		b.WriteString(strings.TrimSpace(variant.URI))
		b.WriteString("\n")
	}
	return b.String()
}
