package data

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "github.com/media-project/media-project/api/common/v1"
	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

func TestPresignS3URLWithQuery_OrderAndCompatibility(t *testing.T) {
	now := time.Date(2026, 12, 17, 14, 0, 0, 0, time.UTC)
	args := []string{http.MethodPut, "http://127.0.0.1:9000", "minioadmin", "minioadmin", "us-east-1", "raw-upload", "raw/guest/vid_123.mp4"}

	legacy, err := PresignS3URL(http.MethodPut, args[1], args[2], args[3], args[4], args[5], args[6], 15*time.Minute, now)
	if err != nil {
		t.Fatalf("PresignS3URL failed: %v", err)
	}
	same, err := PresignS3URLWithQuery(http.MethodPut, args[1], args[2], args[3], args[4], args[5], args[6], nil, 15*time.Minute, now)
	if err != nil {
		t.Fatalf("PresignS3URLWithQuery(nil) failed: %v", err)
	}
	if legacy != same {
		t.Fatalf("PresignS3URLWithQuery changed legacy output:\nlegacy=%s\nnew   =%s", legacy, same)
	}

	signed, err := PresignS3URLWithQuery(
		http.MethodPut,
		args[1], args[2], args[3], args[4], args[5], args[6],
		map[string]string{"partNumber": "2", "uploadId": "uid-1"},
		15*time.Minute,
		now,
	)
	if err != nil {
		t.Fatalf("PresignS3URLWithQuery failed: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Host != "127.0.0.1:9000" || u.Path != "/raw-upload/raw/guest/vid_123.mp4" {
		t.Fatalf("unexpected url base: %s", signed)
	}
	q := u.Query()
	if q.Get("partNumber") != "2" || q.Get("uploadId") != "uid-1" {
		t.Fatalf("missing multipart query params: %s", signed)
	}
	if q.Get("X-Amz-Expires") != "900" || q.Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("unexpected amz params: %s", signed)
	}
	if len(q.Get("X-Amz-Signature")) != 64 {
		t.Fatalf("expected 64-hex signature, got %q", q.Get("X-Amz-Signature"))
	}
	sigIndex := strings.Index(u.RawQuery, "&X-Amz-Signature=")
	if sigIndex <= 0 {
		t.Fatalf("X-Amz-Signature should be appended after canonical query: %s", u.RawQuery)
	}
	canonicalPart := u.RawQuery[:sigIndex]
	entries := strings.Split(canonicalPart, "&")
	keys := make([]string, 0, len(entries))
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("malformed query entry %q", entry)
		}
		keys = append(keys, key)
	}
	if !sort.StringsAreSorted(keys) {
		t.Fatalf("canonical query keys not sorted: %v", keys)
	}
	if len(keys) != 7 {
		t.Fatalf("expected 7 canonical query params, got %v", keys)
	}

	// Extra query parameters cannot override reserved X-Amz-* fields.
	reserved, err := PresignS3URLWithQuery(
		http.MethodPut,
		args[1], args[2], args[3], args[4], args[5], args[6],
		map[string]string{"X-Amz-Algorithm": "EVIL"},
		15*time.Minute,
		now,
	)
	if err != nil {
		t.Fatalf("reserved query presign failed: %v", err)
	}
	ru, _ := url.Parse(reserved)
	if ru.Query().Get("X-Amz-Algorithm") != "AWS4-HMAC-SHA256" {
		t.Fatalf("reserved X-Amz param was overridden: %s", reserved)
	}
}

func TestMinioStorageSigner_MultipartProtocol(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		headers        []http.Header
		completeParts  []completePartXML
		sawUploads     bool
		sawListFirst   bool
		sawListMarker2 bool
		sawDelete      bool
	)
	const objectPath = "/raw-upload/raw/u1/vid_1.mp4"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		headers = append(headers, r.Header.Clone())
		mu.Unlock()
		if r.URL.Path != objectPath {
			t.Errorf("unexpected path %q", r.URL.Path)
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=minioadmin/") ||
			!strings.Contains(auth, "SignedHeaders=") || !strings.Contains(auth, "Signature=") {
			t.Errorf("missing/invalid SigV4 Authorization header: %q", auth)
			http.Error(w, "bad auth", http.StatusForbidden)
			return
		}
		if !strings.Contains(auth, "host;x-amz-content-sha256;x-amz-date") {
			t.Errorf("unexpected signed headers: %q", auth)
		}
		if r.Header.Get("X-Amz-Date") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			t.Errorf("missing amz headers")
		}
		if strings.Contains(r.URL.RawQuery, "X-Amz-Signature") {
			t.Errorf("signed REST request must not use presigned signature query: %s", r.URL.RawQuery)
		}
		switch r.Method {
		case http.MethodPost:
			if _, ok := r.URL.Query()["uploads"]; ok {
				sawUploads = true
				if r.URL.RawQuery != "uploads=" {
					t.Errorf("create multipart query = %q, want uploads=", r.URL.RawQuery)
				}
				if r.Header.Get("Content-Type") != "video/mp4" {
					t.Errorf("content type = %q, want video/mp4", r.Header.Get("Content-Type"))
				}
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>raw-upload</Bucket><Key>raw/u1/vid_1.mp4</Key><UploadId>uid-1</UploadId></InitiateMultipartUploadResult>`)
				return
			}
			if r.URL.Query().Get("uploadId") == "uid-1" {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Errorf("read complete body: %v", err)
				}
				var payload completeMultipartUploadXML
				if err := xml.Unmarshal(body, &payload); err != nil {
					t.Errorf("unmarshal complete body: %v body=%s", err, string(body))
				}
				mu.Lock()
				completeParts = payload.Parts
				mu.Unlock()
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<CompleteMultipartUploadResult><Location>http://example/raw-upload/raw/u1/vid_1.mp4</Location><ETag>&quot;final-etag&quot;</ETag></CompleteMultipartUploadResult>`)
				return
			}
		case http.MethodGet:
			if r.URL.Query().Get("uploadId") != "uid-1" {
				t.Errorf("list uploadId = %q", r.URL.Query().Get("uploadId"))
			}
			marker := r.URL.Query().Get("part-number-marker")
			w.Header().Set("Content-Type", "application/xml")
			switch marker {
			case "":
				sawListFirst = true
				_, _ = io.WriteString(w, `<ListPartsResult><IsTruncated>true</IsTruncated><NextPartNumberMarker>2</NextPartNumberMarker><Part><PartNumber>2</PartNumber><ETag>"e2"</ETag><Size>200</Size></Part><Part><PartNumber>1</PartNumber><ETag>"e1"</ETag><Size>100</Size></Part></ListPartsResult>`)
				return
			case "2":
				sawListMarker2 = true
				_, _ = io.WriteString(w, `<ListPartsResult><IsTruncated>false</IsTruncated><Part><PartNumber>3</PartNumber><ETag>"e3"</ETag><Size>300</Size></Part></ListPartsResult>`)
				return
			default:
				t.Errorf("unexpected part-number-marker %q", marker)
				http.Error(w, "bad marker", http.StatusBadRequest)
				return
			}
		case http.MethodDelete:
			if r.URL.Query().Get("uploadId") != "uid-1" {
				t.Errorf("abort uploadId = %q", r.URL.Query().Get("uploadId"))
			}
			sawDelete = true
			w.WriteHeader(http.StatusNoContent)
			return
		}
		t.Errorf("unexpected request %s %s", r.Method, r.URL.String())
		http.Error(w, "unexpected", http.StatusBadRequest)
	}))
	defer server.Close()

	signer := &MinioStorageSigner{
		Endpoint: server.URL, Bucket: "raw-upload",
		AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
	}
	uploadID, err := signer.CreateMultipartUpload(ctx, "raw/u1/vid_1.mp4", "video/mp4")
	if err != nil || uploadID != "uid-1" {
		t.Fatalf("CreateMultipartUpload = (%q, %v), want uid-1", uploadID, err)
	}
	parts, err := signer.ListParts(ctx, "raw/u1/vid_1.mp4", "uid-1")
	if err != nil {
		t.Fatalf("ListParts failed: %v", err)
	}
	if len(parts) != 3 {
		t.Fatalf("expected 3 parts, got %d", len(parts))
	}
	for i, part := range parts {
		wantNumber := int32(i + 1)
		wantETag := fmt.Sprintf(`"e%d"`, i+1)
		wantSize := int64((i + 1) * 100)
		if part.GetPartNumber() != wantNumber || part.GetEtag() != wantETag || part.GetSizeBytes() != wantSize {
			t.Fatalf("part %d = %+v, want (%d,%s,%d)", i, part, wantNumber, wantETag, wantSize)
		}
	}
	etag, err := signer.CompleteMultipartUpload(ctx, "raw/u1/vid_1.mp4", "uid-1", []*vodv1.UploadedPart{
		{PartNumber: 3, Etag: `"e3"`, SizeBytes: 300},
		{PartNumber: 1, Etag: `"e1"`, SizeBytes: 100},
		{PartNumber: 2, Etag: `"e2"`, SizeBytes: 200},
	})
	if err != nil || etag != `"final-etag"` {
		t.Fatalf("CompleteMultipartUpload = (%q, %v)", etag, err)
	}
	if len(completeParts) != 3 {
		t.Fatalf("complete XML parts = %d, want 3", len(completeParts))
	}
	for i, part := range completeParts {
		if part.PartNumber != int32(i+1) || part.ETag != fmt.Sprintf(`"e%d"`, i+1) {
			t.Fatalf("complete XML part %d = %+v", i, part)
		}
	}
	if err := signer.AbortMultipartUpload(ctx, "raw/u1/vid_1.mp4", "uid-1"); err != nil {
		t.Fatalf("AbortMultipartUpload failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawUploads || !sawListFirst || !sawListMarker2 || !sawDelete {
		t.Fatalf("missing protocol phases: uploads=%v list1=%v list2=%v delete=%v",
			sawUploads, sawListFirst, sawListMarker2, sawDelete)
	}
	if len(headers) != 5 {
		t.Fatalf("expected 5 signed requests (create, list x2, complete, abort), got %d", len(headers))
	}
}

func TestMinioStorageSigner_StatObject(t *testing.T) {
	ctx := context.Background()
	const objectKey = "raw/u1/vid_1.mp4"
	const objectPath = "/raw-upload/raw/u1/vid_1.mp4"

	t.Run("HEAD signV4 request parses content length and etag", func(t *testing.T) {
		type observedRequest struct {
			method      string
			path        string
			rawQuery    string
			auth        string
			amzDate     string
			contentHash string
		}
		observed := make(chan observedRequest, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			observed <- observedRequest{
				method:      r.Method,
				path:        r.URL.Path,
				rawQuery:    r.URL.RawQuery,
				auth:        r.Header.Get("Authorization"),
				amzDate:     r.Header.Get("X-Amz-Date"),
				contentHash: r.Header.Get("X-Amz-Content-Sha256"),
			}
			w.Header().Set("Content-Length", "1024")
			w.Header().Set("ETag", `"abc123etag"`)
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		signer := &MinioStorageSigner{
			Endpoint: server.URL, Bucket: "raw-upload",
			AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
		}
		info, err := signer.StatObject(ctx, objectKey)
		if err != nil {
			t.Fatalf("StatObject failed: %v", err)
		}
		if info.SizeBytes != 1024 || info.ETag != "abc123etag" {
			t.Fatalf("StatObject = %+v, want size=1024 etag=abc123etag", info)
		}

		req := <-observed
		if req.method != http.MethodHead {
			t.Fatalf("method = %q, want HEAD", req.method)
		}
		if req.path != objectPath {
			t.Fatalf("path = %q, want %q", req.path, objectPath)
		}
		if req.rawQuery != "" {
			t.Fatalf("HEAD stat request must not carry query params: %q", req.rawQuery)
		}
		if !strings.HasPrefix(req.auth, "AWS4-HMAC-SHA256 Credential=minioadmin/") ||
			!strings.Contains(req.auth, "SignedHeaders=host;x-amz-content-sha256;x-amz-date") ||
			!strings.Contains(req.auth, "Signature=") {
			t.Fatalf("missing/invalid SigV4 Authorization header: %q", req.auth)
		}
		if req.amzDate == "" || req.contentHash == "" {
			t.Fatalf("missing amz headers: date=%q contentSha=%q", req.amzDate, req.contentHash)
		}
	})

	t.Run("404 maps ErrRawObjectNotFound", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("method = %q, want HEAD", r.Method)
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer server.Close()

		signer := &MinioStorageSigner{
			Endpoint: server.URL, Bucket: "raw-upload",
			AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
		}
		info, err := signer.StatObject(ctx, objectKey)
		if !errors.Is(err, biz.ErrRawObjectNotFound) {
			t.Fatalf("expected ErrRawObjectNotFound, got %v", err)
		}
		if !strings.Contains(err.Error(), objectKey) {
			t.Fatalf("expected error to include object key %q, got %v", objectKey, err)
		}
		if info.SizeBytes != 0 || info.ETag != "" {
			t.Fatalf("expected zero info on 404, got %+v", info)
		}
	})

	t.Run("500 returns stat object status error", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodHead {
				t.Errorf("method = %q, want HEAD", r.Method)
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer server.Close()

		signer := &MinioStorageSigner{
			Endpoint: server.URL, Bucket: "raw-upload",
			AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
		}
		info, err := signer.StatObject(ctx, objectKey)
		if err == nil {
			t.Fatalf("expected error on 500")
		}
		if errors.Is(err, biz.ErrRawObjectNotFound) {
			t.Fatalf("500 must not map to ErrRawObjectNotFound: %v", err)
		}
		if !strings.Contains(err.Error(), "stat object") || !strings.Contains(err.Error(), "500") {
			t.Fatalf("expected stat object 500 error, got %v", err)
		}
		if info.SizeBytes != 0 || info.ETag != "" {
			t.Fatalf("expected zero info on 500, got %+v", info)
		}
	})
}

func TestMinioStorageSigner_PresignUploadPartUsesPublicEndpoint(t *testing.T) {
	signer := &MinioStorageSigner{
		Endpoint:       "http://internal-minio:9000",
		PublicEndpoint: "https://public.example.com",
		Bucket:         "raw-upload",
		AccessKey:      "ak",
		Secret:         "sk",
		Region:         "us-east-1",
	}
	before := time.Now()
	signed, expiresAt, err := signer.PresignUploadPart(context.Background(), "raw/u1/vid_1.mp4", "uid-1", 2, 15*time.Minute)
	if err != nil {
		t.Fatalf("PresignUploadPart failed: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	if u.Host != "public.example.com" || u.Path != "/raw-upload/raw/u1/vid_1.mp4" {
		t.Fatalf("unexpected presigned url: %s", signed)
	}
	q := u.Query()
	if q.Get("partNumber") != "2" || q.Get("uploadId") != "uid-1" || q.Get("X-Amz-Expires") != "900" {
		t.Fatalf("unexpected query params: %s", signed)
	}
	if expiresAt < before.Add(14*time.Minute).Unix() || expiresAt > time.Now().Add(16*time.Minute).Unix() {
		t.Fatalf("unexpected expiresAt %d", expiresAt)
	}

	fallback := &MinioStorageSigner{
		Endpoint: "http://127.0.0.1:9000", Bucket: "b", AccessKey: "ak", Secret: "sk",
	}
	fallbackURL, _, err := fallback.PresignUploadPart(context.Background(), "raw/u1/vid_1.mp4", "uid-1", 1, 15*time.Minute)
	if err != nil {
		t.Fatalf("fallback PresignUploadPart failed: %v", err)
	}
	fu, _ := url.Parse(fallbackURL)
	if fu.Host != "127.0.0.1:9000" {
		t.Fatalf("expected fallback to Endpoint, got %s", fallbackURL)
	}
}

func TestMinioStorageSigner_CompleteMultipartUpload200ErrorXML(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Query().Get("uploadId") != "uid-1" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `<Error><Code>InternalError</Code><Message>merge failed</Message></Error>`)
	}))
	defer server.Close()
	signer := &MinioStorageSigner{
		Endpoint: server.URL, Bucket: "raw-upload",
		AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
	}
	_, err := signer.CompleteMultipartUpload(context.Background(), "raw/u1/vid_1.mp4", "uid-1", []*vodv1.UploadedPart{
		{PartNumber: 1, Etag: `"e1"`},
	})
	if err == nil || !strings.Contains(err.Error(), "InternalError") {
		t.Fatalf("expected S3 XML error even on 200, got %v", err)
	}
}

func TestMinioStorageSigner_ErrorHandling(t *testing.T) {
	status := http.StatusInternalServerError
	body := `<Error><Code>InternalError</Code><Message>boom</Message></Error>`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	signer := &MinioStorageSigner{
		Endpoint: server.URL, Bucket: "raw-upload",
		AccessKey: "minioadmin", Secret: "minioadmin", Region: "us-east-1",
	}
	ctx := context.Background()
	if _, err := signer.CreateMultipartUpload(ctx, "raw/u1/vid_1.mp4", "video/mp4"); err == nil {
		t.Fatalf("expected create error on 500")
	}
	if _, err := signer.ListParts(ctx, "raw/u1/vid_1.mp4", "uid-1"); err == nil {
		t.Fatalf("expected list error on 500")
	}
	if _, err := signer.CompleteMultipartUpload(ctx, "raw/u1/vid_1.mp4", "uid-1", []*vodv1.UploadedPart{{PartNumber: 1}}); err == nil {
		t.Fatalf("expected complete error on 500")
	}
	if err := signer.AbortMultipartUpload(ctx, "raw/u1/vid_1.mp4", "uid-1"); err == nil {
		t.Fatalf("expected abort error on 500")
	}

	// Abort treats 404 (NoSuchUpload) as idempotent success.
	status = http.StatusNotFound
	body = `<Error><Code>NoSuchUpload</Code><Message>gone</Message></Error>`
	if err := signer.AbortMultipartUpload(ctx, "raw/u1/vid_1.mp4", "uid-1"); err != nil {
		t.Fatalf("abort 404 should succeed, got %v", err)
	}

	// Create response missing UploadId is an error.
	status = http.StatusOK
	body = `<InitiateMultipartUploadResult><Bucket>b</Bucket></InitiateMultipartUploadResult>`
	if _, err := signer.CreateMultipartUpload(ctx, "raw/u1/vid_1.mp4", "video/mp4"); err == nil {
		t.Fatalf("expected error for create response missing UploadId")
	}
}

type fakeUploadSessionScanner struct {
	values []any
}

func (f fakeUploadSessionScanner) Scan(dest ...any) error {
	for i, d := range dest {
		switch p := d.(type) {
		case *string:
			*p = f.values[i].(string)
		case *bool:
			*p = f.values[i].(bool)
		case *int64:
			*p = f.values[i].(int64)
		case *int32:
			*p = int32(f.values[i].(int))
		case *time.Time:
			*p = f.values[i].(time.Time)
		default:
			return fmt.Errorf("unsupported scan dest %T", d)
		}
	}
	return nil
}

func TestScanUploadSession_MapsFields(t *testing.T) {
	created := time.Unix(1_700_000_000, 0).UTC()
	expires := created.Add(24 * time.Hour)
	row := fakeUploadSessionScanner{values: []any{
		"sess_1", "vid_1", "owner_1", "raw/owner_1/vid_1.mp4", int64(20 << 20),
		false, expires, created, biz.UploadModeMultipart, "uid-1",
		int64(8 << 20), 3, "sha-big",
	}}
	rec, err := scanUploadSession(row)
	if err != nil {
		t.Fatalf("scanUploadSession failed: %v", err)
	}
	if rec.SessionID != "sess_1" || rec.VideoID != "vid_1" || rec.OwnerUID != "owner_1" ||
		rec.RawObjectKey != "raw/owner_1/vid_1.mp4" || rec.SizeBytes != 20<<20 ||
		rec.Completed || !rec.ExpiresAt.Equal(expires) || !rec.CreatedAt.Equal(created) ||
		rec.UploadMode != biz.UploadModeMultipart || rec.UploadID != "uid-1" ||
		rec.PartSizeBytes != 8<<20 || rec.TotalParts != 3 || rec.SHA256 != "sha-big" {
		t.Fatalf("unexpected scanned record: %+v", rec)
	}
}

func TestMemoryVodRepo_MultipartSessionStore(t *testing.T) {
	ctx := context.Background()
	repo := NewMemoryVodRepo()
	now := time.Now()
	if err := repo.CreateVideo(ctx, &vodv1.VideoAsset{
		VideoId: "vid_mp", OwnerUid: "owner_mp", Title: "mp",
		Status:      vodv1.VideoStatus_VIDEO_STATUS_UPLOADING,
		AuditStatus: commonv1.MediaAuditStatus_MEDIA_AUDIT_STATUS_PENDING,
	}); err != nil {
		t.Fatalf("CreateVideo failed: %v", err)
	}
	rec := biz.MultipartSessionRecord{
		SessionID: "sess_mp", VideoID: "vid_mp", OwnerUID: "owner_mp",
		RawObjectKey: "raw/owner_mp/vid_mp.mp4", SizeBytes: 20 << 20,
		UploadMode: biz.UploadModeMultipart, UploadID: "uid-mp",
		PartSizeBytes: 8 << 20, TotalParts: 3, SHA256: "sha-mp",
		ExpiresAt: now.Add(time.Hour), CreatedAt: now,
	}
	if err := repo.SaveMultipartUploadSession(ctx, rec); err != nil {
		t.Fatalf("SaveMultipartUploadSession failed: %v", err)
	}
	got, err := repo.GetUploadSession(ctx, "vid_mp")
	if err != nil {
		t.Fatalf("GetUploadSession failed: %v", err)
	}
	if got.SessionID != "sess_mp" || got.VideoID != "vid_mp" || got.OwnerUID != "owner_mp" ||
		got.RawObjectKey != rec.RawObjectKey || got.SizeBytes != rec.SizeBytes ||
		got.UploadMode != biz.UploadModeMultipart || got.UploadID != "uid-mp" ||
		got.PartSizeBytes != rec.PartSizeBytes || got.TotalParts != rec.TotalParts ||
		got.SHA256 != "sha-mp" || got.Completed {
		t.Fatalf("unexpected stored record: %+v", got)
	}
	found, err := repo.FindResumableMultipartSession(ctx, "owner_mp", "sha-mp", 20<<20, now)
	if err != nil || found.VideoID != "vid_mp" || found.UploadID != "uid-mp" {
		t.Fatalf("FindResumableMultipartSession = (%+v, %v)", found, err)
	}
	for _, args := range []struct {
		owner string
		sha   string
		size  int64
		now   time.Time
	}{
		{"other", "sha-mp", 20 << 20, now},
		{"owner_mp", "other-sha", 20 << 20, now},
		{"owner_mp", "sha-mp", 21 << 20, now},
		{"owner_mp", "sha-mp", 20 << 20, now.Add(2 * time.Hour)},
	} {
		if _, err := repo.FindResumableMultipartSession(ctx, args.owner, args.sha, args.size, args.now); !commonv1.IsErrorReasonVideoNotFound(err) {
			t.Fatalf("expected no resumable session for %+v, got %v", args, err)
		}
	}

	if err := repo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{}); err == nil {
		t.Fatalf("expected error for empty video_id")
	}
	if err := repo.AbortUploadSession(ctx, "vid_mp"); err != nil {
		t.Fatalf("AbortUploadSession failed: %v", err)
	}
	if _, err := repo.GetUploadSession(ctx, "vid_mp"); !commonv1.IsErrorReasonVideoNotFound(err) {
		t.Fatalf("expected session deleted after abort, got %v", err)
	}
	video, err := repo.GetVideo(ctx, "vid_mp")
	if err != nil || video.GetStatus() != vodv1.VideoStatus_VIDEO_STATUS_FAILED {
		t.Fatalf("expected FAILED video after abort, got %v err=%v", video.GetStatus(), err)
	}
	// Idempotent cleanup on missing session.
	if err := repo.AbortUploadSession(ctx, "vid_mp"); err != nil {
		t.Fatalf("second AbortUploadSession failed: %v", err)
	}
}

func TestPostgresVodRepo_MultipartSessionStore_RequiresPool(t *testing.T) {
	ctx := context.Background()
	var nilRepo *PostgresVodRepo
	if _, err := nilRepo.GetUploadSession(ctx, "vid_1"); err == nil {
		t.Fatalf("expected error for nil repo GetUploadSession")
	}
	if _, err := nilRepo.FindResumableMultipartSession(ctx, "o", "s", 1, time.Now()); err == nil {
		t.Fatalf("expected error for nil repo FindResumableMultipartSession")
	}
	if err := nilRepo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{VideoID: "v"}); err == nil {
		t.Fatalf("expected error for nil repo SaveMultipartUploadSession")
	}
	if err := nilRepo.AbortUploadSession(ctx, "v"); err == nil {
		t.Fatalf("expected error for nil repo AbortUploadSession")
	}
	repo := NewPostgresVodRepo(nil)
	if _, err := repo.GetUploadSession(ctx, "vid_1"); err == nil {
		t.Fatalf("expected error for nil pool GetUploadSession")
	}
	if err := repo.SaveMultipartUploadSession(ctx, biz.MultipartSessionRecord{VideoID: "v"}); err == nil {
		t.Fatalf("expected error for nil pool SaveMultipartUploadSession")
	}
	if err := repo.AbortUploadSession(ctx, "v"); err == nil {
		t.Fatalf("expected error for nil pool AbortUploadSession")
	}
}
