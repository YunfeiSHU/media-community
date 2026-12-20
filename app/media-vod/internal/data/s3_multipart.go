package data

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	vodv1 "github.com/media-project/media-project/api/vod/v1"
	"github.com/media-project/media-project/app/media-vod/internal/biz"
)

const (
	defaultS3RequestTimeout  = 2 * time.Minute
	maxS3ResponseBodyBytes   = 16 << 20
	maxListPartsPages        = 10000
	defaultPresignExpirySecs = int64(900)
	completeMultipartXMLRoot = "CompleteMultipartUpload"
)

var _ biz.StorageSigner = (*MinioStorageSigner)(nil)
var _ biz.MultipartStorageClient = (*MinioStorageSigner)(nil)
var _ biz.ObjectStatClient = (*MinioStorageSigner)(nil)

// PresignS3URLWithQuery generates an AWS SigV4 presigned URL while merging
// extra query parameters (e.g. partNumber/uploadId) into the canonical query.
func PresignS3URLWithQuery(method, baseEndpoint, accessKey, secretKey, region, bucket, objectKey string, extraQuery map[string]string, expires time.Duration, now time.Time) (string, error) {
	parsed, err := url.Parse(strings.TrimRight(baseEndpoint, "/"))
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("minio: invalid endpoint %q", baseEndpoint)
	}
	if accessKey == "" || secretKey == "" {
		return "", fmt.Errorf("minio: access key and secret key are required")
	}
	if region == "" {
		region = "us-east-1"
	}
	sec := int64(expires.Seconds())
	if sec <= 0 {
		sec = defaultPresignExpirySecs
	}
	utc := now.UTC()
	amzDate := utc.Format("20060102T150405Z")
	dateStamp := utc.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)

	canonicalURI := encodeS3Path(bucket, objectKey)
	params := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    accessKey + "/" + scope,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       strconv.FormatInt(sec, 10),
		"X-Amz-SignedHeaders": "host",
	}
	for k, v := range extraQuery {
		if k == "" {
			continue
		}
		if _, reserved := params[k]; reserved {
			continue
		}
		params[k] = v
	}
	canonicalQuery := canonicalQueryString(params)
	canonicalHeaders := "host:" + parsed.Host + "\n"
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		"host",
		"UNSIGNED-PAYLOAD",
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256HexString(canonicalRequest),
	}, "\n")
	signingKey := deriveSigV4Key(secretKey, dateStamp, region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	return fmt.Sprintf("%s://%s%s?%s&X-Amz-Signature=%s", parsed.Scheme, parsed.Host, canonicalURI, canonicalQuery, signature), nil
}

func canonicalQueryString(params map[string]string) string {
	if len(params) == 0 {
		return ""
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, awsURIEncode(k, true)+"="+awsURIEncode(params[k], true))
	}
	return strings.Join(parts, "&")
}

func (s *MinioStorageSigner) backendEndpoint() string {
	if s == nil {
		return ""
	}
	if ep := strings.TrimRight(strings.TrimSpace(s.Endpoint), "/"); ep != "" {
		return ep
	}
	return strings.TrimRight(strings.TrimSpace(s.PublicEndpoint), "/")
}

func (s *MinioStorageSigner) publicEndpoint() string {
	if s == nil {
		return ""
	}
	if ep := strings.TrimRight(strings.TrimSpace(s.PublicEndpoint), "/"); ep != "" {
		return ep
	}
	return strings.TrimRight(strings.TrimSpace(s.Endpoint), "/")
}

type s3ErrorXML struct {
	Code    string `xml:"Code"`
	Message string `xml:"Message"`
}

type initiateMultipartUploadResultXML struct {
	UploadID string `xml:"UploadId"`
}

type listPartsResultXML struct {
	IsTruncated          bool          `xml:"IsTruncated"`
	NextPartNumberMarker int32         `xml:"NextPartNumberMarker"`
	Parts                []listPartXML `xml:"Part"`
}

type listPartXML struct {
	PartNumber int32  `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
	Size       int64  `xml:"Size"`
}

type completeMultipartUploadXML struct {
	XMLName xml.Name          `xml:"CompleteMultipartUpload"`
	Parts   []completePartXML `xml:"Part"`
}

type completePartXML struct {
	PartNumber int32  `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeMultipartUploadResultXML struct {
	Location string `xml:"Location"`
	ETag     string `xml:"ETag"`
}

func parseS3Error(body []byte) error {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || !bytes.Contains(trimmed, []byte("<Error")) {
		return nil
	}
	var e s3ErrorXML
	if err := xml.Unmarshal(trimmed, &e); err != nil || (e.Code == "" && e.Message == "") {
		return fmt.Errorf("s3 error response: %s", strings.TrimSpace(string(trimmed)))
	}
	return fmt.Errorf("s3 error %s: %s", e.Code, e.Message)
}

func s3StatusError(op string, status int, body []byte) error {
	if err := parseS3Error(body); err != nil {
		return fmt.Errorf("minio %s failed with status %d: %w", op, status, err)
	}
	detail := strings.TrimSpace(string(body))
	if detail == "" {
		return fmt.Errorf("minio %s failed with status %d", op, status)
	}
	return fmt.Errorf("minio %s failed with status %d: %s", op, status, detail)
}

func (s *MinioStorageSigner) sendSignedS3Request(
	ctx context.Context,
	method, rawObjectKey string,
	query map[string]string,
	body []byte,
	extraHeaders map[string]string,
) (int, []byte, error) {
	status, respBody, _, err := s.sendSignedS3RequestWithHeaders(ctx, method, rawObjectKey, query, body, extraHeaders)
	return status, respBody, err
}

func (s *MinioStorageSigner) sendSignedS3RequestWithHeaders(
	ctx context.Context,
	method, rawObjectKey string,
	query map[string]string,
	body []byte,
	extraHeaders map[string]string,
) (int, []byte, http.Header, error) {
	endpoint := s.backendEndpoint()
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" {
		return 0, nil, nil, fmt.Errorf("minio: invalid endpoint %q", endpoint)
	}
	if s.AccessKey == "" || s.Secret == "" {
		return 0, nil, nil, fmt.Errorf("minio: access key and secret key are required")
	}
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if query == nil {
		query = map[string]string{}
	}
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	payloadHash := sha256HexString(string(body))
	canonicalURI := encodeS3Path(s.Bucket, rawObjectKey)
	canonicalQuery := canonicalQueryString(query)

	signedHeaderValues := map[string]string{
		"host":                 parsed.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	requestHeaders := make(http.Header)
	for k, v := range extraHeaders {
		if strings.TrimSpace(k) == "" {
			continue
		}
		requestHeaders.Set(k, v)
		signedHeaderValues[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	headerNames := make([]string, 0, len(signedHeaderValues))
	for name := range signedHeaderValues {
		headerNames = append(headerNames, name)
	}
	sort.Strings(headerNames)
	var canonicalHeaders strings.Builder
	for _, name := range headerNames {
		canonicalHeaders.WriteString(name)
		canonicalHeaders.WriteByte(':')
		canonicalHeaders.WriteString(strings.TrimSpace(signedHeaderValues[name]))
		canonicalHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(headerNames, ";")
	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		canonicalURI,
		canonicalQuery,
		canonicalHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		sha256HexString(canonicalRequest),
	}, "\n")
	signingKey := deriveSigV4Key(s.Secret, dateStamp, region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
	authorization := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.AccessKey, scope, signedHeaders, signature,
	)

	requestURL := fmt.Sprintf("%s://%s%s", parsed.Scheme, parsed.Host, canonicalURI)
	if canonicalQuery != "" {
		requestURL += "?" + canonicalQuery
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, strings.ToUpper(method), requestURL, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	if body != nil {
		req.ContentLength = int64(len(body))
	}
	for k, values := range requestHeaders {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	req.Host = parsed.Host
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("Authorization", authorization)

	client := &http.Client{Timeout: defaultS3RequestTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxS3ResponseBodyBytes))
	if err != nil {
		return resp.StatusCode, nil, resp.Header.Clone(), err
	}
	return resp.StatusCode, respBody, resp.Header.Clone(), nil
}

// StatObject fetches raw object metadata with a signed HEAD request.
func (s *MinioStorageSigner) StatObject(ctx context.Context, rawObjectKey string) (biz.RawObjectInfo, error) {
	rawObjectKey = strings.TrimSpace(rawObjectKey)
	if rawObjectKey == "" {
		return biz.RawObjectInfo{}, fmt.Errorf("minio: object key is required")
	}
	status, body, headers, err := s.sendSignedS3RequestWithHeaders(ctx, http.MethodHead, rawObjectKey, nil, nil, nil)
	if err != nil {
		return biz.RawObjectInfo{}, err
	}
	if status == http.StatusNotFound {
		return biz.RawObjectInfo{}, fmt.Errorf("minio stat object %s: %w", rawObjectKey, biz.ErrRawObjectNotFound)
	}
	if status < 200 || status >= 300 {
		return biz.RawObjectInfo{}, s3StatusError("stat object", status, body)
	}
	var sizeBytes int64
	if rawLength := strings.TrimSpace(headers.Get("Content-Length")); rawLength != "" {
		parsedLength, parseErr := strconv.ParseInt(rawLength, 10, 64)
		if parseErr != nil {
			return biz.RawObjectInfo{}, fmt.Errorf("minio: parse stat object content-length %q: %w", rawLength, parseErr)
		}
		sizeBytes = parsedLength
	}
	etag := strings.Trim(strings.TrimSpace(headers.Get("ETag")), `"`)
	return biz.RawObjectInfo{SizeBytes: sizeBytes, ETag: etag}, nil
}

// CreateMultipartUpload initiates an S3 multipart upload and returns its UploadId.
func (s *MinioStorageSigner) CreateMultipartUpload(ctx context.Context, rawObjectKey, contentType string) (string, error) {
	if strings.TrimSpace(rawObjectKey) == "" {
		return "", fmt.Errorf("minio: object key is required")
	}
	headers := map[string]string{}
	if ct := strings.TrimSpace(contentType); ct != "" {
		headers["Content-Type"] = ct
	}
	status, body, err := s.sendSignedS3Request(ctx, http.MethodPost, rawObjectKey, map[string]string{"uploads": ""}, nil, headers)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", s3StatusError("create multipart upload", status, body)
	}
	if err := parseS3Error(body); err != nil {
		return "", err
	}
	var result initiateMultipartUploadResultXML
	if err := xml.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("minio: parse create multipart upload response: %w", err)
	}
	uploadID := strings.TrimSpace(result.UploadID)
	if uploadID == "" {
		return "", fmt.Errorf("minio: create multipart upload response missing UploadId")
	}
	return uploadID, nil
}

// PresignUploadPart issues a browser-facing presigned PUT URL for a single part.
func (s *MinioStorageSigner) PresignUploadPart(_ context.Context, rawObjectKey, uploadID string, partNumber int32, ttl time.Duration) (string, int64, error) {
	if strings.TrimSpace(rawObjectKey) == "" {
		return "", 0, fmt.Errorf("minio: object key is required")
	}
	if strings.TrimSpace(uploadID) == "" {
		return "", 0, fmt.Errorf("minio: upload_id is required")
	}
	if partNumber <= 0 {
		return "", 0, fmt.Errorf("minio: part_number must be positive")
	}
	sec := int64(ttl.Seconds())
	if sec <= 0 {
		sec = defaultPresignExpirySecs
		ttl = time.Duration(sec) * time.Second
	} else {
		ttl = time.Duration(sec) * time.Second
	}
	now := time.Now()
	query := map[string]string{
		"partNumber": strconv.Itoa(int(partNumber)),
		"uploadId":   uploadID,
	}
	signedURL, err := PresignS3URLWithQuery(
		http.MethodPut,
		s.publicEndpoint(),
		s.AccessKey,
		s.Secret,
		s.Region,
		s.Bucket,
		rawObjectKey,
		query,
		ttl,
		now,
	)
	if err != nil {
		return "", 0, err
	}
	return signedURL, now.Add(ttl).Unix(), nil
}

// ListParts lists all uploaded parts, following IsTruncated pagination.
func (s *MinioStorageSigner) ListParts(ctx context.Context, rawObjectKey, uploadID string) ([]*vodv1.UploadedPart, error) {
	if strings.TrimSpace(rawObjectKey) == "" {
		return nil, fmt.Errorf("minio: object key is required")
	}
	if strings.TrimSpace(uploadID) == "" {
		return nil, fmt.Errorf("minio: upload_id is required")
	}
	var marker int32
	all := make([]*vodv1.UploadedPart, 0)
	for page := 0; page < maxListPartsPages; page++ {
		query := map[string]string{"uploadId": uploadID}
		if marker > 0 {
			query["part-number-marker"] = strconv.Itoa(int(marker))
		}
		status, body, err := s.sendSignedS3Request(ctx, http.MethodGet, rawObjectKey, query, nil, nil)
		if err != nil {
			return nil, err
		}
		if status < 200 || status >= 300 {
			return nil, s3StatusError("list parts", status, body)
		}
		if err := parseS3Error(body); err != nil {
			return nil, err
		}
		var result listPartsResultXML
		if err := xml.Unmarshal(body, &result); err != nil {
			return nil, fmt.Errorf("minio: parse list parts response: %w", err)
		}
		for _, part := range result.Parts {
			if part.PartNumber <= 0 {
				continue
			}
			all = append(all, &vodv1.UploadedPart{
				PartNumber: part.PartNumber,
				Etag:       part.ETag,
				SizeBytes:  part.Size,
			})
		}
		if !result.IsTruncated {
			break
		}
		if result.NextPartNumberMarker <= marker {
			break
		}
		marker = result.NextPartNumberMarker
	}
	sort.SliceStable(all, func(i, j int) bool {
		return all[i].GetPartNumber() < all[j].GetPartNumber()
	})
	return all, nil
}

// CompleteMultipartUpload merges uploaded parts into the final object.
func (s *MinioStorageSigner) CompleteMultipartUpload(ctx context.Context, rawObjectKey, uploadID string, parts []*vodv1.UploadedPart) (string, error) {
	if strings.TrimSpace(rawObjectKey) == "" {
		return "", fmt.Errorf("minio: object key is required")
	}
	if strings.TrimSpace(uploadID) == "" {
		return "", fmt.Errorf("minio: upload_id is required")
	}
	sortedParts := make([]*vodv1.UploadedPart, 0, len(parts))
	for _, part := range parts {
		if part == nil {
			continue
		}
		sortedParts = append(sortedParts, part)
	}
	sort.SliceStable(sortedParts, func(i, j int) bool {
		return sortedParts[i].GetPartNumber() < sortedParts[j].GetPartNumber()
	})
	payload := completeMultipartUploadXML{
		XMLName: xml.Name{Local: completeMultipartXMLRoot},
		Parts:   make([]completePartXML, 0, len(sortedParts)),
	}
	for _, part := range sortedParts {
		payload.Parts = append(payload.Parts, completePartXML{
			PartNumber: part.GetPartNumber(),
			ETag:       part.GetEtag(),
		})
	}
	body, err := xml.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("minio: marshal complete multipart upload request: %w", err)
	}
	status, respBody, err := s.sendSignedS3Request(
		ctx,
		http.MethodPost,
		rawObjectKey,
		map[string]string{"uploadId": uploadID},
		body,
		map[string]string{"Content-Type": "application/xml"},
	)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		return "", s3StatusError("complete multipart upload", status, respBody)
	}
	if err := parseS3Error(respBody); err != nil {
		return "", err
	}
	if len(bytes.TrimSpace(respBody)) == 0 {
		return "", nil
	}
	var result completeMultipartUploadResultXML
	if err := xml.Unmarshal(respBody, &result); err != nil {
		return "", fmt.Errorf("minio: parse complete multipart upload response: %w", err)
	}
	return strings.TrimSpace(result.ETag), nil
}

// AbortMultipartUpload aborts an in-flight multipart upload; 404 is idempotent success.
func (s *MinioStorageSigner) AbortMultipartUpload(ctx context.Context, rawObjectKey, uploadID string) error {
	if strings.TrimSpace(rawObjectKey) == "" {
		return fmt.Errorf("minio: object key is required")
	}
	if strings.TrimSpace(uploadID) == "" {
		return fmt.Errorf("minio: upload_id is required")
	}
	status, body, err := s.sendSignedS3Request(ctx, http.MethodDelete, rawObjectKey, map[string]string{"uploadId": uploadID}, nil, nil)
	if err != nil {
		return err
	}
	if status == http.StatusOK || status == http.StatusNoContent || status == http.StatusNotFound {
		return nil
	}
	if status >= 200 && status < 300 {
		return nil
	}
	return s3StatusError("abort multipart upload", status, body)
}
