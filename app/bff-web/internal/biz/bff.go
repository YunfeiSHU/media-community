package biz

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	drmv1 "github.com/media-project/media-project/api/drm/v1"
	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	interactv1 "github.com/media-project/media-project/api/interact/v1"
	livev1 "github.com/media-project/media-project/api/live/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/pkg/middleware"
	"golang.org/x/sync/errgroup"
	"google.golang.org/protobuf/proto"
)

// DownstreamClients bundles gRPC clients used by bff-web without any direct DB access.
type DownstreamClients struct {
	Qoe      qoev1.QoeServiceClient
	Vod      vodv1.VodServiceClient
	Live     livev1.LiveServiceClient
	Gslb     gslbv1.GslbServiceClient
	Drm      drmv1.DrmServiceClient
	Interact interactv1.InteractServiceClient
}

// BffUsecase handles concurrent aggregation and graceful degradation for Web/H5.
type BffUsecase struct {
	studio              studioProbe
	clients             DownstreamClients
	aggTimeout          time.Duration
	policy              HEVCPolicy // hot-reloaded via HotConfigStore("bff.hevc.policy")
	liveProber          LiveStreamProber
	liveHLSPublicPrefix string
	mu                  sync.RWMutex

	hevcTotalRequests   atomic.Int64
	hevcEnabledRequests atomic.Int64
}

// NewBffUsecase constructs a BffUsecase with <=1.5s bounded aggregation timeout.
func NewBffUsecase(clients DownstreamClients) *BffUsecase {
	return &BffUsecase{
		clients:             clients,
		aggTimeout:          1500 * time.Millisecond,
		policy:              DefaultHEVCPolicy(),
		liveHLSPublicPrefix: liveHLSPublicPrefixFromEnv(),
	}
}

// SetHEVCGrayRate updates the H.265 rollout percentage (0..100) dynamically.
func (uc *BffUsecase) SetHEVCGrayRate(pct int) {
	uc.mu.Lock()
	defer uc.mu.Unlock()
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	uc.policy.GrayRate = pct
}

func (uc *BffUsecase) isHEVCAllowed(userUID string, clientSupported bool) bool {
	if !clientSupported {
		return false
	}
	return uc.CurrentHEVCPolicy().Allowed(userUID)
}

func callerUID(ctx context.Context) (string, bool) {
	uid, isVIP, _ := callerIdentity(ctx)
	return uid, isVIP
}

func callerIdentity(ctx context.Context) (uid string, isVIP bool, authenticated bool) {
	if c, ok := middleware.UserClaimsFromContext(ctx); ok && c.UserID != "" {
		return c.UserID, c.IsVIP, true
	}
	if guestID := middleware.GuestIDFromContext(ctx); guestID != "" {
		return guestID, false, false
	}
	return "guest", false, false
}

// CreateVodUpload forwards upload session creation with authenticated owner_uid.
func (uc *BffUsecase) CreateVodUpload(ctx context.Context, req *bffwebv1.CreateVodUploadRequest) (*bffwebv1.CreateVodUploadResponse, error) {
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.CreateUploadSession(ctx, &vodv1.CreateUploadSessionRequest{
		OwnerUid:  uid,
		Title:     req.GetTitle(),
		Filename:  req.GetFilename(),
		SizeBytes: req.GetSizeBytes(),
		Sha256:    req.GetSha256(),
		EnableDrm: req.GetEnableDrm(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.CreateVodUploadResponse{
		VideoId:       resp.GetVideoId(),
		InstantHit:    resp.GetInstantHit(),
		UploadUrl:     resp.GetUploadUrl(),
		TusEndpoint:   resp.GetTusEndpoint(),
		RawObjectKey:  resp.GetRawObjectKey(),
		ExpiresAtUnix: resp.GetExpiresAtUnix(),
		UploadMode:    resp.GetUploadMode(),
		UploadId:      resp.GetUploadId(),
		PartSizeBytes: resp.GetPartSizeBytes(),
		TotalParts:    resp.GetTotalParts(),
		Resumed:       resp.GetResumed(),
		UploadedParts: resp.GetUploadedParts(),
	}, nil
}

// CompleteVodUpload completes an upload and triggers transcode.
func (uc *BffUsecase) CompleteVodUpload(ctx context.Context, req *bffwebv1.CompleteVodUploadRequest) (*bffwebv1.CompleteVodUploadResponse, error) {
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.CompleteUpload(ctx, &vodv1.CompleteUploadRequest{
		VideoId:      req.GetVideoId(),
		RawObjectKey: req.GetRawObjectKey(),
		UploadId:     req.GetUploadId(),
		Parts:        req.GetParts(),
		OwnerUid:     uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.CompleteVodUploadResponse{
		WorkflowId: resp.GetWorkflowId(),
		Status:     resp.GetStatus(),
	}, nil
}

// SignVodUploadParts issues presigned part URLs for a multipart upload owned by the caller.
func (uc *BffUsecase) SignVodUploadParts(ctx context.Context, req *bffwebv1.SignVodUploadPartsRequest) (*bffwebv1.SignVodUploadPartsResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if len(req.GetPartNumbers()) == 0 {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("part_numbers is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.SignUploadParts(ctx, &vodv1.SignUploadPartsRequest{
		VideoId:     videoID,
		OwnerUid:    uid,
		UploadId:    req.GetUploadId(),
		PartNumbers: req.GetPartNumbers(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.SignVodUploadPartsResponse{
		VideoId:  resp.GetVideoId(),
		UploadId: resp.GetUploadId(),
		Parts:    resp.GetParts(),
	}, nil
}

// ListVodUploadParts lists already-uploaded parts for a multipart upload owned by the caller.
func (uc *BffUsecase) ListVodUploadParts(ctx context.Context, req *bffwebv1.ListVodUploadPartsRequest) (*bffwebv1.ListVodUploadPartsResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.ListUploadParts(ctx, &vodv1.ListUploadPartsRequest{
		VideoId:  videoID,
		OwnerUid: uid,
		UploadId: req.GetUploadId(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ListVodUploadPartsResponse{
		VideoId:       resp.GetVideoId(),
		UploadId:      resp.GetUploadId(),
		PartSizeBytes: resp.GetPartSizeBytes(),
		TotalParts:    resp.GetTotalParts(),
		Parts:         resp.GetParts(),
	}, nil
}

// AbortVodUpload aborts a multipart upload owned by the caller and releases S3 fragments.
func (uc *BffUsecase) AbortVodUpload(ctx context.Context, req *bffwebv1.AbortVodUploadRequest) (*bffwebv1.AbortVodUploadResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.AbortUpload(ctx, &vodv1.AbortUploadRequest{
		VideoId:  videoID,
		OwnerUid: uid,
		UploadId: req.GetUploadId(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.AbortVodUploadResponse{Aborted: resp.GetAborted()}, nil
}

// ListVodVideos lists ready VOD assets.
func (uc *BffUsecase) ListVodVideos(ctx context.Context, req *bffwebv1.ListVodVideosRequest) (*bffwebv1.ListVodVideosResponse, error) {
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	resp, err := uc.clients.Vod.ListVideos(ctx, &vodv1.ListVideosRequest{
		Page:      req.GetPage(),
		OwnerUid:  req.GetOwnerUid(),
		OnlyReady: req.GetOnlyReady(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ListVodVideosResponse{
		Videos: resp.GetVideos(),
		Page:   resp.GetPage(),
	}, nil
}

// RecordVodWatchHistory forwards a watch progress snapshot for the caller.
func (uc *BffUsecase) RecordVodWatchHistory(ctx context.Context, req *bffwebv1.RecordVodWatchHistoryRequest) (*bffwebv1.RecordVodWatchHistoryResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.RecordWatchHistory(ctx, &vodv1.RecordWatchHistoryRequest{
		UserUid:     uid,
		VideoId:     videoID,
		Episode:     req.GetEpisode(),
		PositionSec: req.GetPositionSec(),
		DurationSec: req.GetDurationSec(),
		Title:       req.GetTitle(),
		CoverPath:   req.GetCoverPath(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.RecordVodWatchHistoryResponse{Item: resp.GetItem()}, nil
}

// ListVodWatchHistory forwards a paginated history query for the caller.
func (uc *BffUsecase) ListVodWatchHistory(ctx context.Context, req *bffwebv1.ListVodWatchHistoryRequest) (*bffwebv1.ListVodWatchHistoryResponse, error) {
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.ListWatchHistory(ctx, &vodv1.ListWatchHistoryRequest{
		UserUid:        uid,
		Page:           req.GetPage(),
		OnlyUnfinished: req.GetOnlyUnfinished(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ListVodWatchHistoryResponse{
		Items: resp.GetItems(),
		Page:  resp.GetPage(),
	}, nil
}

// DeleteVodWatchHistory deletes one history entry for the caller.
func (uc *BffUsecase) DeleteVodWatchHistory(ctx context.Context, req *bffwebv1.DeleteVodWatchHistoryRequest) (*bffwebv1.DeleteVodWatchHistoryResponse, error) {
	videoID := strings.TrimSpace(req.GetVideoId())
	if videoID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.DeleteWatchHistoryItem(ctx, &vodv1.DeleteWatchHistoryItemRequest{
		UserUid: uid,
		VideoId: videoID,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.DeleteVodWatchHistoryResponse{Deleted: resp.GetDeleted()}, nil
}

// ClearVodWatchHistory clears every history entry for the caller.
func (uc *BffUsecase) ClearVodWatchHistory(ctx context.Context, req *bffwebv1.ClearVodWatchHistoryRequest) (*bffwebv1.ClearVodWatchHistoryResponse, error) {
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Vod.ClearWatchHistory(ctx, &vodv1.ClearWatchHistoryRequest{UserUid: uid})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ClearVodWatchHistoryResponse{DeletedCount: resp.GetDeletedCount()}, nil
}

func resolveTrustedGeo(ctx context.Context, clientRegion, clientISP string) (string, string) {
	region := strings.TrimSpace(clientRegion)
	isp := strings.TrimSpace(clientISP)
	if geo, ok := middleware.TrustedGeoFromContext(ctx); ok {
		if geo.Region != "" {
			region = geo.Region
		}
		if geo.ISP != "" {
			isp = geo.ISP
		}
	}
	return region, isp
}

// GetVodPlayback aggregates video metadata, GSLB DASH/HLS lines, and DRM PlayToken concurrently.
func (uc *BffUsecase) GetVodPlayback(ctx context.Context, req *bffwebv1.GetVodPlaybackRequest) (*bffwebv1.GetVodPlaybackResponse, error) {
	if req.GetVideoId() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("video_id is required")
	}
	if uc.clients.Vod == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("vod service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()

	uid, isVIP := callerUID(ctx)
	region, isp := resolveTrustedGeo(ctx, req.GetRegion(), req.GetIsp())
	hevcEnabled := uc.isHEVCAllowed(uid, req.GetHevcSupported())
	uc.recordHEVCRequest(hevcEnabled)

	videoResp, err := uc.clients.Vod.GetVideo(ctx, &vodv1.GetVideoRequest{VideoId: req.GetVideoId()})
	if err != nil {
		return nil, err
	}
	video := videoResp.GetVideo()
	if video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_READY {
		return nil, commonv1.ErrorErrorReasonVideoNotFound("video %s is not ready for playback", video.GetVideoId())
	}

	var (
		mu        sync.Mutex
		dashLines []*gslbv1.SignedStreamLine
		hlsLines  []*gslbv1.SignedStreamLine
		drmToken  *drmv1.IssuePlayTokenResponse
		degraded  []string
	)

	g, gctx := errgroup.WithContext(ctx)

	if uc.clients.Gslb == nil {
		degraded = append(degraded, "gslb-dash", "gslb-hls")
		dashLines = fallbackLines(video.GetDashManifestPath())
		hlsLines = fallbackLines(video.GetHlsManifestPath())
	}
	if uc.clients.Gslb != nil {
		g.Go(func() error {
			dResp, derr := uc.clients.Gslb.DispatchStream(gctx, &gslbv1.DispatchStreamRequest{
				ResourceId:    video.GetVideoId(),
				ObjectPath:    video.GetDashManifestPath(),
				Kind:          gslbv1.StreamKind_STREAM_KIND_VOD_DASH,
				Region:        region,
				Isp:           isp,
				UserUid:       uid,
				HevcSupported: hevcEnabled,
			})
			mu.Lock()
			defer mu.Unlock()
			lines := dResp.GetLines()
			if derr != nil || len(lines) == 0 {
				degraded = append(degraded, "gslb-dash")
				dashLines = fallbackLines(video.GetDashManifestPath())
			} else {
				dashLines = lines
			}
			return nil
		})
		g.Go(func() error {
			hResp, herr := uc.clients.Gslb.DispatchStream(gctx, &gslbv1.DispatchStreamRequest{
				ResourceId:    video.GetVideoId(),
				ObjectPath:    video.GetHlsManifestPath(),
				Kind:          gslbv1.StreamKind_STREAM_KIND_VOD_HLS,
				Region:        region,
				Isp:           isp,
				UserUid:       uid,
				HevcSupported: hevcEnabled,
			})
			mu.Lock()
			defer mu.Unlock()
			lines := hResp.GetLines()
			if herr != nil || len(lines) == 0 {
				degraded = append(degraded, "gslb-hls")
				hlsLines = fallbackLines(video.GetHlsManifestPath())
			} else {
				hlsLines = lines
			}
			return nil
		})
	}

	if video.GetDrmEnabled() {
		if uc.clients.Drm != nil {
			g.Go(func() error {
				tResp, terr := uc.clients.Drm.IssuePlayToken(gctx, &drmv1.IssuePlayTokenRequest{
					VideoId:     video.GetVideoId(),
					UserUid:     uid,
					IsVip:       isVIP,
					VipRequired: video.GetVipRequired(),
				})
				mu.Lock()
				defer mu.Unlock()
				if terr != nil {
					degraded = append(degraded, "drm-license")
				} else {
					drmToken = tResp
				}
				return nil
			})
		} else {
			degraded = append(degraded, "drm-license")
		}
	}

	_ = g.Wait()

	return &bffwebv1.GetVodPlaybackResponse{
		Video:           video,
		DashLines:       dashLines,
		HlsLines:        hlsLines,
		Drm:             drmToken,
		HevcEnabled:     hevcEnabled,
		DegradedModules: degraded,
	}, nil
}

// CreateLiveRoom provisions a live room for the authenticated anchor.
func (uc *BffUsecase) CreateLiveRoom(ctx context.Context, req *bffwebv1.CreateLiveRoomRequest) (*bffwebv1.CreateLiveRoomResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.CreateRoom(ctx, &livev1.CreateRoomRequest{
		AnchorUid:   uid,
		Title:       req.GetTitle(),
		MaxMicSlots: req.GetMaxMicSlots(),
	})
	if err != nil {
		return nil, err
	}
	issueStudioCookie(ctx, resp.GetRoom())
	return &bffwebv1.CreateLiveRoomResponse{
		Room:    resp.GetRoom(),
		PushUrl: resp.GetPushUrl(),
	}, nil
}

// EnterLiveRoom concurrently fetches room state, CDN lines, and Centrifugo WS token,
// degrading gracefully if non-critical downstreams fail.
func (uc *BffUsecase) EnterLiveRoom(ctx context.Context, req *bffwebv1.EnterLiveRoomRequest) (*bffwebv1.EnterLiveRoomResponse, error) {
	if req.GetRoomId() == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()

	uid, _, authenticated := callerIdentity(ctx)
	region, isp := resolveTrustedGeo(ctx, req.GetRegion(), req.GetIsp())
	hevcEnabled := uc.isHEVCAllowed(uid, req.GetHevcSupported())
	uc.recordHEVCRequest(hevcEnabled)

	roomResp, err := uc.clients.Live.GetRoom(ctx, &livev1.GetRoomRequest{RoomId: req.GetRoomId()})
	if err != nil {
		return nil, err
	}
	room := roomResp.GetRoom()
	if room == nil {
		return nil, commonv1.ErrorErrorReasonRoomNotFound("room %s not found", req.GetRoomId())
	}
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_BANNED {
		return nil, commonv1.ErrorErrorReasonContentModerationBlocked("room is banned")
	}
	if !authenticated || uid == "" || uid != room.GetAnchorUid() {
		sanitized := proto.Clone(room).(*livev1.LiveRoom)
		sanitized.StreamKey = ""
		sanitized.PublishId = ""
		sanitized.StopPendingUntil = 0
		room = sanitized
	}

	activeStream := room.GetSrsStream()
	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC && strings.TrimSpace(room.GetMixSrsStream()) != "" {
		activeStream = strings.TrimSpace(room.GetMixSrsStream())
	}
	flvPath := fmt.Sprintf("/%s/%s.flv", room.GetSrsApp(), activeStream)
	hlsPath := fmt.Sprintf("/%s/%s.m3u8", room.GetSrsApp(), activeStream)
	masterHLSURL := fmt.Sprintf("/api/v1/live/rooms/%s/master.m3u8", room.GetRoomId())

	var (
		mu              sync.Mutex
		flvLines        []*gslbv1.SignedStreamLine
		hlsLines        []*gslbv1.SignedStreamLine
		wsToken         *interactv1.IssueWsTokenResponse
		activePk        *livev1.PkSession
		degraded        []string
		abrMode         = "pull_on_demand"
		abrProfiles     = []*commonv1.MediaProfile{defaultLiveOriginProfile(room)}
		abrMasterHLSURL = masterHLSURL
	)

	if uc.clients.Gslb == nil {
		degraded = append(degraded, "gslb-flv", "gslb-hls")
		flvLines = fallbackLiveLines(flvPath)
		hlsLines = fallbackLiveLines(hlsPath)
	}
	if uc.clients.Interact == nil {
		degraded = append(degraded, "interact")
	}

	g, gctx := errgroup.WithContext(ctx)

	if uc.clients.Gslb != nil {
		g.Go(func() error {
			resp, derr := uc.clients.Gslb.DispatchStream(gctx, &gslbv1.DispatchStreamRequest{
				ResourceId:    room.GetRoomId(),
				ObjectPath:    flvPath,
				Kind:          gslbv1.StreamKind_STREAM_KIND_LIVE_FLV,
				Region:        region,
				Isp:           isp,
				UserUid:       uid,
				HevcSupported: hevcEnabled,
			})
			mu.Lock()
			defer mu.Unlock()
			lines := resp.GetLines()
			if derr != nil || len(lines) == 0 {
				degraded = append(degraded, "gslb-flv")
				flvLines = fallbackLiveLines(flvPath)
			} else {
				flvLines = lines
			}
			return nil
		})
		g.Go(func() error {
			resp, derr := uc.clients.Gslb.DispatchStream(gctx, &gslbv1.DispatchStreamRequest{
				ResourceId:    room.GetRoomId(),
				ObjectPath:    hlsPath,
				Kind:          gslbv1.StreamKind_STREAM_KIND_LIVE_HLS,
				Region:        region,
				Isp:           isp,
				UserUid:       uid,
				HevcSupported: hevcEnabled,
			})
			mu.Lock()
			defer mu.Unlock()
			lines := resp.GetLines()
			if derr != nil || len(lines) == 0 {
				degraded = append(degraded, "gslb-hls")
				hlsLines = fallbackLiveLines(hlsPath)
			} else {
				hlsLines = lines
			}
			return nil
		})
	}

	if uc.clients.Interact != nil {
		g.Go(func() error {
			resp, ierr := uc.clients.Interact.IssueWsToken(gctx, &interactv1.IssueWsTokenRequest{
				RoomId:   room.GetRoomId(),
				UserUid:  uid,
				Nickname: uid,
			})
			mu.Lock()
			defer mu.Unlock()
			if ierr != nil {
				degraded = append(degraded, "interact")
			} else {
				wsToken = resp
			}
			return nil
		})
	}

	// Strategy C: entering a live room must stay read-only (0 EnsureLiveABR
	// calls, 0 transcoding). Advertise the optional downward ABR profiles based
	// on the probed origin stream so the player can lazily trigger transcoding
	// only when a viewer actually selects a derived rendition or HLS.
	g.Go(func() error {
		profiles := uc.readonlyLiveABRProfiles(gctx, room)
		mu.Lock()
		abrProfiles = profiles
		mu.Unlock()
		return nil
	})

	if room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LIVE || room.GetStatus() == livev1.RoomStatus_ROOM_STATUS_LINK_MIC {
		g.Go(func() error {
			pkResp, pkErr := getActivePkSessionSafe(gctx, uc.clients.Live, room.GetRoomId())
			if pkErr == nil && pkResp.GetSession() != nil {
				mu.Lock()
				activePk = pkResp.GetSession()
				mu.Unlock()
			}
			return nil
		})
	}

	_ = g.Wait()

	return &bffwebv1.EnterLiveRoomResponse{
		Room:            room,
		FlvLines:        flvLines,
		HlsLines:        hlsLines,
		Ws:              wsToken,
		DegradedModules: degraded,
		AbrMasterHlsUrl: abrMasterHLSURL,
		AbrProfiles:     abrProfiles,
		AbrMode:         abrMode,
		ActivePk:        activePk,
	}, nil
}

// StartLinkMic enables link-mic on the anchor's room and issues the anchor RTC token.
func (uc *BffUsecase) StartLinkMic(ctx context.Context, req *bffwebv1.StartLinkMicRequest) (*bffwebv1.StartLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.StartLinkMic(ctx, &livev1.StartLinkMicRequest{
		RoomId:      req.GetRoomId(),
		OperatorUid: uid,
		GuestUids:   req.GetGuestUids(),
		Layout:      req.GetLayout(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.StartLinkMicResponse{
		LivekitRoomName: resp.GetLivekitRoomName(),
		EgressId:        resp.GetEgressId(),
		AnchorRtcToken:  resp.GetAnchorRtcToken(),
		MixSrsStream:    resp.GetMixSrsStream(),
	}, nil
}

// StopLinkMic disables link-mic on the anchor's room and stops egress.
func (uc *BffUsecase) StopLinkMic(ctx context.Context, req *bffwebv1.StopLinkMicRequest) (*bffwebv1.StopLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.StopLinkMic(ctx, &livev1.StopLinkMicRequest{
		RoomId:      req.GetRoomId(),
		OperatorUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.StopLinkMicResponse{
		Status:          resp.GetStatus(),
		StoppedEgressId: resp.GetStoppedEgressId(),
	}, nil
}

// ApplyLinkMic submits a viewer link-mic application for the caller.
func (uc *BffUsecase) ApplyLinkMic(ctx context.Context, req *bffwebv1.ApplyLinkMicRequest) (*bffwebv1.ApplyLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.ApplyLinkMic(ctx, &livev1.ApplyLinkMicRequest{
		RoomId:       req.GetRoomId(),
		ApplicantUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ApplyLinkMicResponse{Application: resp.GetApplication()}, nil
}

// ListLinkMicApplications returns the room's link-mic applications for the anchor.
func (uc *BffUsecase) ListLinkMicApplications(ctx context.Context, req *bffwebv1.ListLinkMicApplicationsRequest) (*bffwebv1.ListLinkMicApplicationsResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.ListLinkMicApplications(ctx, &livev1.ListLinkMicApplicationsRequest{
		RoomId:      req.GetRoomId(),
		OperatorUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ListLinkMicApplicationsResponse{Applications: resp.GetApplications()}, nil
}

// ApproveLinkMic approves a guest's pending link-mic application.
func (uc *BffUsecase) ApproveLinkMic(ctx context.Context, req *bffwebv1.ApproveLinkMicRequest) (*bffwebv1.ApproveLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.DecideLinkMicApplication(ctx, &livev1.DecideLinkMicApplicationRequest{
		RoomId:       req.GetRoomId(),
		OperatorUid:  uid,
		ApplicantUid: req.GetApplicantUid(),
		Approve:      true,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.ApproveLinkMicResponse{Application: resp.GetApplication()}, nil
}

// RejectLinkMic rejects a guest's pending link-mic application.
func (uc *BffUsecase) RejectLinkMic(ctx context.Context, req *bffwebv1.RejectLinkMicRequest) (*bffwebv1.RejectLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.DecideLinkMicApplication(ctx, &livev1.DecideLinkMicApplicationRequest{
		RoomId:       req.GetRoomId(),
		OperatorUid:  uid,
		ApplicantUid: req.GetApplicantUid(),
		Approve:      false,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.RejectLinkMicResponse{Application: resp.GetApplication()}, nil
}

// StartPkBattle creates an INVITED PK battle between the anchor's room and an opponent room.
func (uc *BffUsecase) StartPkBattle(ctx context.Context, req *bffwebv1.StartPkBattleRequest) (*bffwebv1.StartPkBattleResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.StartPkBattle(ctx, &livev1.StartPkBattleRequest{
		HomeRoomId:  req.GetRoomId(),
		AwayRoomId:  req.GetAwayRoomId(),
		OperatorUid: uid,
		DurationSec: req.GetDurationSec(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.StartPkBattleResponse{Session: resp.GetSession()}, nil
}

// AcceptPkBattle accepts an invited PK battle as the away anchor.
func (uc *BffUsecase) AcceptPkBattle(ctx context.Context, req *bffwebv1.AcceptPkBattleRequest) (*bffwebv1.AcceptPkBattleResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.AcceptPkBattle(ctx, &livev1.AcceptPkBattleRequest{
		PkId:        req.GetPkId(),
		OperatorUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.AcceptPkBattleResponse{Session: resp.GetSession()}, nil
}

// EndPkBattle settles or cancels an active/invited PK battle.
func (uc *BffUsecase) EndPkBattle(ctx context.Context, req *bffwebv1.EndPkBattleRequest) (*bffwebv1.EndPkBattleResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.EndPkBattle(ctx, &livev1.EndPkBattleRequest{
		PkId:        req.GetPkId(),
		OperatorUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.EndPkBattleResponse{Session: resp.GetSession()}, nil
}

// GetActivePkSession returns the active or invited PK session for a room.
func (uc *BffUsecase) GetActivePkSession(ctx context.Context, req *bffwebv1.GetActivePkSessionRequest) (*bffwebv1.GetActivePkSessionResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	resp, err := uc.clients.Live.GetActivePkSession(ctx, &livev1.GetActivePkSessionRequest{
		RoomId: req.GetRoomId(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.GetActivePkSessionResponse{Session: resp.GetSession()}, nil
}

func getActivePkSessionSafe(ctx context.Context, client livev1.LiveServiceClient, roomID string) (resp *livev1.GetActivePkSessionResponse, err error) {
	if client == nil {
		return nil, fmt.Errorf("live service is not configured")
	}
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = fmt.Errorf("get active pk panicked: %v", r)
		}
	}()
	return client.GetActivePkSession(ctx, &livev1.GetActivePkSessionRequest{RoomId: roomID})
}

func addPkScoreSafe(ctx context.Context, client livev1.LiveServiceClient, roomID, receiverUID string, deltaCents int64) (resp *livev1.AddPkScoreResponse, err error) {
	if client == nil || deltaCents <= 0 {
		return nil, nil
	}
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = fmt.Errorf("add pk score panicked: %v", r)
		}
	}()
	return client.AddPkScore(ctx, &livev1.AddPkScoreRequest{
		RoomId:      roomID,
		ReceiverUid: receiverUID,
		DeltaCents:  deltaCents,
	})
}

// JoinLinkMic delegates RTC join token request with caller UID.
func (uc *BffUsecase) JoinLinkMic(ctx context.Context, req *bffwebv1.JoinLinkMicRequest) (*bffwebv1.JoinLinkMicResponse, error) {
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Live.JoinLinkMic(ctx, &livev1.JoinLinkMicRequest{
		RoomId:  req.GetRoomId(),
		UserUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.JoinLinkMicResponse{
		LivekitRoomName: resp.GetLivekitRoomName(),
		RtcToken:        resp.GetRtcToken(),
	}, nil
}

// LeaveLinkMic forwards a self-leave, anchor kick, or mute request to live-ctrl.
// The authenticated caller is always forwarded as operator_uid; an empty
// targetUID defaults to the operator for self-leave/mute.
func (uc *BffUsecase) LeaveLinkMic(ctx context.Context, roomID, targetUID string, muteOnly bool) (*livev1.LeaveLinkMicResponse, error) {
	roomID = strings.TrimSpace(roomID)
	if roomID == "" {
		return nil, commonv1.ErrorErrorReasonInvalidArgument("room_id is required")
	}
	if uc.clients.Live == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("live service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	target := strings.TrimSpace(targetUID)
	if target == "" {
		target = uid
	}
	return uc.clients.Live.LeaveLinkMic(ctx, &livev1.LeaveLinkMicRequest{
		RoomId:      roomID,
		OperatorUid: uid,
		TargetUid:   target,
		MuteOnly:    muteOnly,
	})
}

// SendDanmaku forwards danmaku to interact service.
func (uc *BffUsecase) SendDanmaku(ctx context.Context, req *bffwebv1.SendDanmakuRequest) (*bffwebv1.SendDanmakuResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Interact.SendDanmaku(ctx, &interactv1.SendDanmakuRequest{
		RoomId:  req.GetRoomId(),
		UserUid: uid,
		Content: req.GetContent(),
		Color:   req.GetColor(),
		Mode:    req.GetMode(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.SendDanmakuResponse{
		Accepted:  resp.GetAccepted(),
		Throttled: resp.GetThrottled(),
		Moderated: resp.GetModerated(),
		MessageId: resp.GetMessageId(),
	}, nil
}

// SendGift forwards atomic gift payment to interact service.
func (uc *BffUsecase) SendGift(ctx context.Context, req *bffwebv1.SendGiftRequest) (*bffwebv1.SendGiftResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Interact.SendGift(ctx, &interactv1.SendGiftRequest{
		RoomId:         req.GetRoomId(),
		SenderUid:      uid,
		ReceiverUid:    req.GetReceiverUid(),
		GiftId:         req.GetGiftId(),
		Quantity:       req.GetQuantity(),
		UnitPriceCents: req.GetUnitPriceCents(), //nolint:staticcheck // forwarded for server-side tamper detection (BUG-004)
		IdempotencyKey: req.GetIdempotencyKey(),
	})
	if err != nil {
		return nil, err
	}
	if !resp.GetDeduplicated() && resp.GetTotalCents() > 0 && uc.clients.Live != nil {
		_, _ = addPkScoreSafe(ctx, uc.clients.Live, req.GetRoomId(), req.GetReceiverUid(), resp.GetTotalCents())
	}
	return &bffwebv1.SendGiftResponse{
		LedgerId:              resp.GetLedgerId(),
		RemainingBalanceCents: resp.GetRemainingBalanceCents(),
		Deduplicated:          resp.GetDeduplicated(),
		TotalCents:            resp.GetTotalCents(),
	}, nil
}

// SendLike forwards aggregated likes to interact with the caller's identity.
func (uc *BffUsecase) SendLike(ctx context.Context, req *bffwebv1.SendLikeRequest) (*bffwebv1.SendLikeResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Interact.SendLike(ctx, &interactv1.SendLikeRequest{
		RoomId:  req.GetRoomId(),
		UserUid: uid,
		Count:   req.GetCount(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.SendLikeResponse{
		AggregatedWindowCount: resp.GetAggregatedWindowCount(),
	}, nil
}

// GetWalletBalance forwards the caller's real wallet balance query to interact.
func (uc *BffUsecase) GetWalletBalance(ctx context.Context, req *bffwebv1.GetWalletBalanceRequest) (*bffwebv1.GetWalletBalanceResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Interact.GetWalletBalance(ctx, &interactv1.GetWalletBalanceRequest{
		UserUid: uid,
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.GetWalletBalanceResponse{BalanceCents: resp.GetBalanceCents()}, nil
}

// RechargeWallet forwards an idempotent recharge request for the authenticated caller.
func (uc *BffUsecase) RechargeWallet(ctx context.Context, req *bffwebv1.RechargeWalletRequest) (*bffwebv1.RechargeWalletResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	uid, _ := callerUID(ctx)
	resp, err := uc.clients.Interact.RechargeWallet(ctx, &interactv1.RechargeWalletRequest{
		UserUid:        uid,
		AmountCents:    req.GetAmountCents(),
		IdempotencyKey: req.GetIdempotencyKey(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.RechargeWalletResponse{
		BalanceCents: resp.GetBalanceCents(),
		Deduplicated: resp.GetDeduplicated(),
	}, nil
}

// GetRoomContributions forwards the room contribution ranking query to interact.
func (uc *BffUsecase) GetRoomContributions(ctx context.Context, req *bffwebv1.GetRoomContributionsRequest) (*bffwebv1.GetRoomContributionsResponse, error) {
	if uc.clients.Interact == nil {
		return nil, commonv1.ErrorErrorReasonUnspecified("interact service is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, uc.aggTimeout)
	defer cancel()
	resp, err := uc.clients.Interact.GetRoomContributions(ctx, &interactv1.GetRoomContributionsRequest{
		RoomId: req.GetRoomId(),
		Limit:  req.GetLimit(),
	})
	if err != nil {
		return nil, err
	}
	return &bffwebv1.GetRoomContributionsResponse{Entries: resp.GetEntries()}, nil
}

func fallbackLines(path string) []*gslbv1.SignedStreamLine {
	if path == "" {
		return nil
	}
	return []*gslbv1.SignedStreamLine{
		{
			Provider:      "local-origin",
			Priority:      1,
			Url:           "http://localhost:9000/vod-media/" + path,
			ExpiresAtUnix: time.Now().Add(10 * time.Minute).Unix(),
			Codec:         commonv1.VideoCodec_VIDEO_CODEC_H264,
		},
	}
}

func fallbackLiveLines(path string) []*gslbv1.SignedStreamLine {
	return []*gslbv1.SignedStreamLine{
		{
			Provider:      "local-srs",
			Priority:      1,
			Url:           "http://localhost:8080" + path,
			ExpiresAtUnix: time.Now().Add(10 * time.Minute).Unix(),
			Codec:         commonv1.VideoCodec_VIDEO_CODEC_H264,
		},
	}
}
