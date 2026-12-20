package biz_test

import (
	"context"
	"errors"
	"testing"

	bffwebv1 "github.com/media-project/media-project/api/bff/web/v1"
	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/bff-web/internal/biz"
	"github.com/media-project/media-project/pkg/middleware"
	"google.golang.org/grpc"
)

type multipartStubVodClient struct {
	vodv1.VodServiceClient
	createResp      *vodv1.CreateUploadSessionResponse
	completeResp    *vodv1.CompleteUploadResponse
	signResp        *vodv1.SignUploadPartsResponse
	listResp        *vodv1.ListUploadPartsResponse
	abortResp       *vodv1.AbortUploadResponse
	err             error
	lastCreateReq   *vodv1.CreateUploadSessionRequest
	lastCompleteReq *vodv1.CompleteUploadRequest
	lastSignReq     *vodv1.SignUploadPartsRequest
	lastListReq     *vodv1.ListUploadPartsRequest
	lastAbortReq    *vodv1.AbortUploadRequest
	deadlineSeen    bool
	downstreamCalls int
}

func (s *multipartStubVodClient) recordDeadline(ctx context.Context) {
	s.downstreamCalls++
	if _, ok := ctx.Deadline(); ok {
		s.deadlineSeen = true
	}
}

func (s *multipartStubVodClient) CreateUploadSession(ctx context.Context, req *vodv1.CreateUploadSessionRequest, _ ...grpc.CallOption) (*vodv1.CreateUploadSessionResponse, error) {
	s.recordDeadline(ctx)
	s.lastCreateReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.createResp != nil {
		return s.createResp, nil
	}
	return &vodv1.CreateUploadSessionResponse{}, nil
}

func (s *multipartStubVodClient) CompleteUpload(ctx context.Context, req *vodv1.CompleteUploadRequest, _ ...grpc.CallOption) (*vodv1.CompleteUploadResponse, error) {
	s.recordDeadline(ctx)
	s.lastCompleteReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.completeResp != nil {
		return s.completeResp, nil
	}
	return &vodv1.CompleteUploadResponse{}, nil
}

func (s *multipartStubVodClient) SignUploadParts(ctx context.Context, req *vodv1.SignUploadPartsRequest, _ ...grpc.CallOption) (*vodv1.SignUploadPartsResponse, error) {
	s.recordDeadline(ctx)
	s.lastSignReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.signResp != nil {
		return s.signResp, nil
	}
	return &vodv1.SignUploadPartsResponse{}, nil
}

func (s *multipartStubVodClient) ListUploadParts(ctx context.Context, req *vodv1.ListUploadPartsRequest, _ ...grpc.CallOption) (*vodv1.ListUploadPartsResponse, error) {
	s.recordDeadline(ctx)
	s.lastListReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.listResp != nil {
		return s.listResp, nil
	}
	return &vodv1.ListUploadPartsResponse{}, nil
}

func (s *multipartStubVodClient) AbortUpload(ctx context.Context, req *vodv1.AbortUploadRequest, _ ...grpc.CallOption) (*vodv1.AbortUploadResponse, error) {
	s.recordDeadline(ctx)
	s.lastAbortReq = req
	if s.err != nil {
		return nil, s.err
	}
	if s.abortResp != nil {
		return s.abortResp, nil
	}
	return &vodv1.AbortUploadResponse{}, nil
}

func TestBffUsecase_CreateVodUploadSinglePutCompatibility(t *testing.T) {
	vodClient := &multipartStubVodClient{
		createResp: &vodv1.CreateUploadSessionResponse{
			VideoId:       "vid_single",
			UploadUrl:     "http://minio/raw-upload/single",
			TusEndpoint:   "http://tus/endpoint",
			RawObjectKey:  "raw/u-88/vid_single.mp4",
			ExpiresAtUnix: 1_700_000_600,
			UploadMode:    "single",
		},
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-88"})

	resp, err := uc.CreateVodUpload(ctx, &bffwebv1.CreateVodUploadRequest{
		Title:     "legacy upload",
		Filename:  "movie.mp4",
		SizeBytes: 1024,
		Sha256:    "abc123",
		EnableDrm: true,
	})
	if err != nil {
		t.Fatalf("CreateVodUpload failed: %v", err)
	}
	if resp.GetVideoId() != "vid_single" || resp.GetUploadUrl() != "http://minio/raw-upload/single" ||
		resp.GetTusEndpoint() != "http://tus/endpoint" || resp.GetRawObjectKey() != "raw/u-88/vid_single.mp4" ||
		resp.GetExpiresAtUnix() != 1_700_000_600 || resp.GetUploadMode() != "single" {
		t.Fatalf("unexpected single PUT response: %+v", resp)
	}
	if resp.GetUploadId() != "" || resp.GetPartSizeBytes() != 0 || resp.GetTotalParts() != 0 ||
		resp.GetResumed() || len(resp.GetUploadedParts()) != 0 {
		t.Fatalf("single PUT response must not carry multipart fields: %+v", resp)
	}
	req := vodClient.lastCreateReq
	if req.GetOwnerUid() != "u-88" || req.GetTitle() != "legacy upload" || req.GetFilename() != "movie.mp4" ||
		req.GetSizeBytes() != 1024 || req.GetSha256() != "abc123" || !req.GetEnableDrm() {
		t.Fatalf("create upload request fields not forwarded: %+v", req)
	}
	if !vodClient.deadlineSeen {
		t.Fatalf("expected downstream context deadline boundary")
	}
}

func TestBffUsecase_CreateVodUploadMultipartFields(t *testing.T) {
	t.Run("new multipart session", func(t *testing.T) {
		vodClient := &multipartStubVodClient{
			createResp: &vodv1.CreateUploadSessionResponse{
				VideoId:       "vid_mp",
				RawObjectKey:  "raw/u-1/vid_mp.mp4",
				UploadMode:    "multipart",
				UploadId:      "upload-abc",
				PartSizeBytes: 8 * 1024 * 1024,
				TotalParts:    4,
			},
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-1"})

		resp, err := uc.CreateVodUpload(ctx, &bffwebv1.CreateVodUploadRequest{
			Title:     "4k raw",
			Filename:  "raw.mp4",
			SizeBytes: 30 * 1024 * 1024,
			Sha256:    "deadbeef",
		})
		if err != nil {
			t.Fatalf("CreateVodUpload failed: %v", err)
		}
		if resp.GetUploadMode() != "multipart" || resp.GetUploadId() != "upload-abc" ||
			resp.GetPartSizeBytes() != 8*1024*1024 || resp.GetTotalParts() != 4 || resp.GetResumed() {
			t.Fatalf("unexpected multipart response: %+v", resp)
		}
		if len(resp.GetUploadedParts()) != 0 {
			t.Fatalf("new multipart session must not report uploaded parts: %+v", resp.GetUploadedParts())
		}
	})

	t.Run("resumed multipart session", func(t *testing.T) {
		uploaded := []*vodv1.UploadedPart{
			{PartNumber: 1, Etag: "etag-1", SizeBytes: 8 * 1024 * 1024},
			{PartNumber: 3, Etag: "etag-3", SizeBytes: 4 * 1024 * 1024},
		}
		vodClient := &multipartStubVodClient{
			createResp: &vodv1.CreateUploadSessionResponse{
				VideoId:       "vid_resume",
				UploadMode:    "multipart",
				UploadId:      "upload-resume",
				PartSizeBytes: 8 * 1024 * 1024,
				TotalParts:    4,
				Resumed:       true,
				UploadedParts: uploaded,
			},
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-2"})

		resp, err := uc.CreateVodUpload(ctx, &bffwebv1.CreateVodUploadRequest{
			Title:     "resume me",
			Filename:  "resume.mp4",
			SizeBytes: 30 * 1024 * 1024,
			Sha256:    "deadbeef",
		})
		if err != nil {
			t.Fatalf("CreateVodUpload failed: %v", err)
		}
		if !resp.GetResumed() || resp.GetUploadId() != "upload-resume" ||
			resp.GetPartSizeBytes() != 8*1024*1024 || resp.GetTotalParts() != 4 {
			t.Fatalf("unexpected resumed response: %+v", resp)
		}
		parts := resp.GetUploadedParts()
		if len(parts) != 2 || parts[0].GetPartNumber() != 1 || parts[0].GetEtag() != "etag-1" ||
			parts[0].GetSizeBytes() != 8*1024*1024 || parts[1].GetPartNumber() != 3 ||
			parts[1].GetEtag() != "etag-3" || parts[1].GetSizeBytes() != 4*1024*1024 {
			t.Fatalf("uploaded_parts not forwarded: %+v", parts)
		}
	})
}

func TestBffUsecase_SignVodUploadPartsForwardsOwnerAndDeadline(t *testing.T) {
	vodClient := &multipartStubVodClient{
		signResp: &vodv1.SignUploadPartsResponse{
			VideoId:  "vid_1",
			UploadId: "upload-1",
			Parts: []*vodv1.SignedUploadPart{
				{PartNumber: 1, UploadUrl: "http://minio/part1", ExpiresAtUnix: 1_700_000_100},
				{PartNumber: 2, UploadUrl: "http://minio/part2", ExpiresAtUnix: 1_700_000_200},
			},
		},
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-77"})

	resp, err := uc.SignVodUploadParts(ctx, &bffwebv1.SignVodUploadPartsRequest{
		VideoId:     "vid_1",
		UploadId:    "upload-1",
		PartNumbers: []int32{1, 2},
	})
	if err != nil {
		t.Fatalf("SignVodUploadParts failed: %v", err)
	}
	if resp.GetVideoId() != "vid_1" || resp.GetUploadId() != "upload-1" || len(resp.GetParts()) != 2 {
		t.Fatalf("unexpected sign response: %+v", resp)
	}
	if resp.GetParts()[0].GetUploadUrl() != "http://minio/part1" || resp.GetParts()[1].GetPartNumber() != 2 {
		t.Fatalf("signed parts not forwarded: %+v", resp.GetParts())
	}
	req := vodClient.lastSignReq
	if req.GetOwnerUid() != "u-77" || req.GetVideoId() != "vid_1" || req.GetUploadId() != "upload-1" {
		t.Fatalf("sign request fields not forwarded: %+v", req)
	}
	if len(req.GetPartNumbers()) != 2 || req.GetPartNumbers()[0] != 1 || req.GetPartNumbers()[1] != 2 {
		t.Fatalf("part_numbers not forwarded: %+v", req.GetPartNumbers())
	}
	if !vodClient.deadlineSeen {
		t.Fatalf("expected downstream context deadline boundary")
	}
}

func TestBffUsecase_SignVodUploadPartsValidationAndGuestFallback(t *testing.T) {
	vodClient := &multipartStubVodClient{}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := context.Background()

	cases := []struct {
		name string
		req  *bffwebv1.SignVodUploadPartsRequest
	}{
		{name: "empty video_id", req: &bffwebv1.SignVodUploadPartsRequest{PartNumbers: []int32{1}}},
		{name: "blank video_id", req: &bffwebv1.SignVodUploadPartsRequest{VideoId: "   ", PartNumbers: []int32{1}}},
		{name: "empty part_numbers", req: &bffwebv1.SignVodUploadPartsRequest{VideoId: "vid_1"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := uc.SignVodUploadParts(ctx, tc.req); !commonv1.IsErrorReasonInvalidArgument(err) {
				t.Fatalf("expected InvalidArgument, got %v", err)
			}
		})
	}
	if vodClient.downstreamCalls != 0 {
		t.Fatalf("validation errors must not call downstream, got %d calls", vodClient.downstreamCalls)
	}

	if _, err := uc.SignVodUploadParts(ctx, &bffwebv1.SignVodUploadPartsRequest{
		VideoId:     "vid_guest",
		UploadId:    "upload-guest",
		PartNumbers: []int32{1},
	}); err != nil {
		t.Fatalf("guest sign failed: %v", err)
	}
	if vodClient.lastSignReq.GetOwnerUid() != "guest" {
		t.Fatalf("unauthenticated sign owner_uid = %q, want guest", vodClient.lastSignReq.GetOwnerUid())
	}
}

func TestBffUsecase_ListVodUploadParts(t *testing.T) {
	vodClient := &multipartStubVodClient{
		listResp: &vodv1.ListUploadPartsResponse{
			VideoId:       "vid_list",
			UploadId:      "upload-list",
			PartSizeBytes: 8 * 1024 * 1024,
			TotalParts:    5,
			Parts: []*vodv1.UploadedPart{
				{PartNumber: 1, Etag: "e1", SizeBytes: 8 * 1024 * 1024},
				{PartNumber: 2, Etag: "e2", SizeBytes: 8 * 1024 * 1024},
			},
		},
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-33"})

	resp, err := uc.ListVodUploadParts(ctx, &bffwebv1.ListVodUploadPartsRequest{
		VideoId:  "vid_list",
		UploadId: "upload-list",
	})
	if err != nil {
		t.Fatalf("ListVodUploadParts failed: %v", err)
	}
	if resp.GetVideoId() != "vid_list" || resp.GetUploadId() != "upload-list" ||
		resp.GetPartSizeBytes() != 8*1024*1024 || resp.GetTotalParts() != 5 || len(resp.GetParts()) != 2 {
		t.Fatalf("unexpected list response: %+v", resp)
	}
	if resp.GetParts()[1].GetPartNumber() != 2 || resp.GetParts()[1].GetEtag() != "e2" {
		t.Fatalf("uploaded parts not forwarded: %+v", resp.GetParts())
	}
	req := vodClient.lastListReq
	if req.GetOwnerUid() != "u-33" || req.GetVideoId() != "vid_list" || req.GetUploadId() != "upload-list" {
		t.Fatalf("list request fields not forwarded: %+v", req)
	}
	if !vodClient.deadlineSeen {
		t.Fatalf("expected downstream context deadline boundary")
	}

	callsBefore := vodClient.downstreamCalls
	if _, err := uc.ListVodUploadParts(ctx, &bffwebv1.ListVodUploadPartsRequest{VideoId: "  "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for blank video_id, got %v", err)
	}
	if vodClient.downstreamCalls != callsBefore {
		t.Fatalf("validation errors must not call downstream")
	}
}

func TestBffUsecase_CompleteVodUploadMultipartAndSinglePutCompatibility(t *testing.T) {
	t.Run("multipart parts passthrough", func(t *testing.T) {
		vodClient := &multipartStubVodClient{
			completeResp: &vodv1.CompleteUploadResponse{
				WorkflowId: "wf-1",
				Status:     vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
			},
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
		ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-55"})

		parts := []*vodv1.UploadedPart{
			{PartNumber: 1, Etag: "etag-1"},
			{PartNumber: 2, Etag: "etag-2"},
		}
		resp, err := uc.CompleteVodUpload(ctx, &bffwebv1.CompleteVodUploadRequest{
			VideoId:      "vid_mp",
			RawObjectKey: "raw/u-55/vid_mp.mp4",
			UploadId:     "upload-mp",
			Parts:        parts,
		})
		if err != nil {
			t.Fatalf("CompleteVodUpload failed: %v", err)
		}
		if resp.GetWorkflowId() != "wf-1" || resp.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING {
			t.Fatalf("unexpected complete response: %+v", resp)
		}
		req := vodClient.lastCompleteReq
		if req.GetVideoId() != "vid_mp" || req.GetRawObjectKey() != "raw/u-55/vid_mp.mp4" ||
			req.GetUploadId() != "upload-mp" || len(req.GetParts()) != 2 || req.GetOwnerUid() != "u-55" {
			t.Fatalf("complete request fields not forwarded: %+v", req)
		}
		if req.GetParts()[0].GetPartNumber() != 1 || req.GetParts()[0].GetEtag() != "etag-1" ||
			req.GetParts()[1].GetPartNumber() != 2 || req.GetParts()[1].GetEtag() != "etag-2" {
			t.Fatalf("complete parts not forwarded: %+v", req.GetParts())
		}
		if !vodClient.deadlineSeen {
			t.Fatalf("expected downstream context deadline boundary")
		}
	})

	t.Run("single PUT without upload_id or parts", func(t *testing.T) {
		vodClient := &multipartStubVodClient{
			completeResp: &vodv1.CompleteUploadResponse{
				WorkflowId: "wf-single",
				Status:     vodv1.VideoStatus_VIDEO_STATUS_TRANSCODING,
			},
		}
		uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})

		resp, err := uc.CompleteVodUpload(context.Background(), &bffwebv1.CompleteVodUploadRequest{
			VideoId:      "vid_single",
			RawObjectKey: "raw/guest/vid_single.mp4",
		})
		if err != nil {
			t.Fatalf("CompleteVodUpload single PUT failed: %v", err)
		}
		if resp.GetWorkflowId() != "wf-single" {
			t.Fatalf("unexpected single PUT complete response: %+v", resp)
		}
		req := vodClient.lastCompleteReq
		if req.GetUploadId() != "" || len(req.GetParts()) != 0 {
			t.Fatalf("single PUT must not carry multipart fields: %+v", req)
		}
		if req.GetOwnerUid() != "guest" {
			t.Fatalf("unauthenticated complete owner_uid = %q, want guest", req.GetOwnerUid())
		}
	})
}

func TestBffUsecase_AbortVodUpload(t *testing.T) {
	vodClient := &multipartStubVodClient{
		abortResp: &vodv1.AbortUploadResponse{Aborted: true},
	}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := middleware.WithUserClaims(context.Background(), middleware.UserClaims{UserID: "u-44"})

	resp, err := uc.AbortVodUpload(ctx, &bffwebv1.AbortVodUploadRequest{
		VideoId:  "vid_abort",
		UploadId: "upload-abort",
	})
	if err != nil {
		t.Fatalf("AbortVodUpload failed: %v", err)
	}
	if !resp.GetAborted() {
		t.Fatalf("expected aborted=true, got %+v", resp)
	}
	req := vodClient.lastAbortReq
	if req.GetOwnerUid() != "u-44" || req.GetVideoId() != "vid_abort" || req.GetUploadId() != "upload-abort" {
		t.Fatalf("abort request fields not forwarded: %+v", req)
	}
	if !vodClient.deadlineSeen {
		t.Fatalf("expected downstream context deadline boundary")
	}

	callsBefore := vodClient.downstreamCalls
	if _, err := uc.AbortVodUpload(ctx, &bffwebv1.AbortVodUploadRequest{VideoId: " "}); !commonv1.IsErrorReasonInvalidArgument(err) {
		t.Fatalf("expected InvalidArgument for blank video_id, got %v", err)
	}
	if vodClient.downstreamCalls != callsBefore {
		t.Fatalf("validation errors must not call downstream")
	}
}

func TestBffUsecase_VodMultipartDownstreamErrorsAndMissingClient(t *testing.T) {
	downstreamErr := errors.New("vod unavailable")
	vodClient := &multipartStubVodClient{err: downstreamErr}
	uc := biz.NewBffUsecase(biz.DownstreamClients{Vod: vodClient})
	ctx := context.Background()

	if _, err := uc.CreateVodUpload(ctx, &bffwebv1.CreateVodUploadRequest{}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected create downstream error, got %v", err)
	}
	if _, err := uc.CompleteVodUpload(ctx, &bffwebv1.CompleteVodUploadRequest{VideoId: "vid_1"}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected complete downstream error, got %v", err)
	}
	if _, err := uc.SignVodUploadParts(ctx, &bffwebv1.SignVodUploadPartsRequest{VideoId: "vid_1", PartNumbers: []int32{1}}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected sign downstream error, got %v", err)
	}
	if _, err := uc.ListVodUploadParts(ctx, &bffwebv1.ListVodUploadPartsRequest{VideoId: "vid_1"}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected list downstream error, got %v", err)
	}
	if _, err := uc.AbortVodUpload(ctx, &bffwebv1.AbortVodUploadRequest{VideoId: "vid_1"}); !errors.Is(err, downstreamErr) {
		t.Fatalf("expected abort downstream error, got %v", err)
	}

	noVod := biz.NewBffUsecase(biz.DownstreamClients{})
	if _, err := noVod.CreateVodUpload(ctx, &bffwebv1.CreateVodUploadRequest{}); err == nil {
		t.Fatalf("expected error when vod client is nil for create")
	}
	if _, err := noVod.CompleteVodUpload(ctx, &bffwebv1.CompleteVodUploadRequest{VideoId: "vid_1"}); err == nil {
		t.Fatalf("expected error when vod client is nil for complete")
	}
	if _, err := noVod.SignVodUploadParts(ctx, &bffwebv1.SignVodUploadPartsRequest{VideoId: "vid_1", PartNumbers: []int32{1}}); err == nil {
		t.Fatalf("expected error when vod client is nil for sign")
	}
	if _, err := noVod.ListVodUploadParts(ctx, &bffwebv1.ListVodUploadPartsRequest{VideoId: "vid_1"}); err == nil {
		t.Fatalf("expected error when vod client is nil for list")
	}
	if _, err := noVod.AbortVodUpload(ctx, &bffwebv1.AbortVodUploadRequest{VideoId: "vid_1"}); err == nil {
		t.Fatalf("expected error when vod client is nil for abort")
	}
}
