package data

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/segmentio/kafka-go"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	qoev1 "github.com/media-project/media-project/api/qoe/v1"
)

func TestNewQoeMetricRowFromEvent_ClampsAndFormats(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC).UnixMilli()
	row := NewQoeMetricRowFromEvent(&qoev1.QoeEvent{
		SessionId:       " sess-1 ",
		ResourceId:      " vid-1 ",
		UserUid:         " u-1 ",
		CdnProvider:     " aliyun ",
		Region:          " cn-east ",
		Isp:             " telecom ",
		PlayerKernel:    " shaka ",
		Codec:           " h264 ",
		TtffMs:          -10,
		StallCount:      -2,
		StallDurationMs: -20,
		ErrorCode:       -3,
		SwitchedCdn:     true,
		TimestampMs:     ts,
	})
	if row.ResourceID != "vid-1" || row.CdnProvider != "aliyun" || row.SessionID != "sess-1" {
		t.Fatalf("unexpected trimmed row: %+v", row)
	}
	if row.TTFFMs != 0 || row.StallCount != 0 || row.StallDurationMs != 0 || row.ErrorCode != 0 {
		t.Fatalf("negative fields not clamped: %+v", row)
	}
	if row.SwitchedCDN != 1 || row.TimestampMs != ts {
		t.Fatalf("unexpected switched/timestamp: %+v", row)
	}
	if row.EventTime != "2026-01-02 03:04:05.678" {
		t.Fatalf("event_time = %q", row.EventTime)
	}
}

func TestBuildQoeJSONEachRow(t *testing.T) {
	rows := []QoeMetricRow{
		{ResourceID: "vid-1", CdnProvider: "aliyun", TimestampMs: 1_700_000_000_000, TTFFMs: 800},
		{ResourceID: "vid-2", CdnProvider: "tencent", TimestampMs: 1_700_000_001_000, StallCount: 2},
	}
	body, err := BuildQoeJSONEachRow(rows)
	if err != nil {
		t.Fatalf("BuildQoeJSONEachRow failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want 2: %s", len(lines), body)
	}
	for i, line := range lines {
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("line %d invalid json: %v", i, err)
		}
		if decoded["resource_id"] == "" || decoded["event_time"] == "" {
			t.Fatalf("line %d missing columns: %s", i, line)
		}
		if _, ok := decoded["ttff_ms"]; !ok {
			t.Fatalf("line %d missing ttff_ms: %s", i, line)
		}
	}
}

func TestDecodeQoeMetricBatch_FormatsAndFiltering(t *testing.T) {
	envelope := []byte(`{"events":[
		{"resource_id":"vid-1","cdn_provider":"aliyun","timestamp_ms":1700000000000},
		{"resource_id":"","cdn_provider":"broken"},
		{"resource_id":"vid-2","cdn_provider":"tencent"}
	]}`)
	rows, err := DecodeQoeMetricBatch(envelope)
	if err != nil || len(rows) != 2 {
		t.Fatalf("envelope decode rows=%d err=%v", len(rows), err)
	}
	arrayRows, err := DecodeQoeMetricBatch([]byte(`[{"resource_id":"vid-3","cdn_provider":"aws"}]`))
	if err != nil || len(arrayRows) != 1 || arrayRows[0].ResourceID != "vid-3" {
		t.Fatalf("array decode rows=%+v err=%v", arrayRows, err)
	}
	single, err := DecodeQoeMetricBatch([]byte(`{"resource_id":"vid-4","cdn_provider":"gcp"}`))
	if err != nil || len(single) != 1 || single[0].CdnProvider != "gcp" {
		t.Fatalf("single decode rows=%+v err=%v", single, err)
	}
	empty, err := DecodeQoeMetricBatch([]byte(`{"resource_id":"","cdn_provider":""}`))
	if err != nil || len(empty) != 0 {
		t.Fatalf("invalid row should be filtered: rows=%+v err=%v", empty, err)
	}
	if _, err := DecodeQoeMetricBatch([]byte(`{not-json`)); err == nil {
		t.Fatalf("expected decode error for malformed json")
	}
}

func TestQoeInsertURL_ExactEncodedQuery(t *testing.T) {
	got := QoeInsertURL("http://127.0.0.1:8123/")
	want := "http://127.0.0.1:8123/?query=INSERT%20INTO%20qoe_player_metrics%20FORMAT%20JSONEachRow"
	if got != want {
		t.Fatalf("QoeInsertURL = %q, want %q", got, want)
	}
}

func TestClickHouseQoeConsumer_WriteRowsHTTP(t *testing.T) {
	var mu sync.Mutex
	var gotMethod, gotURI, gotBody string
	var gotContentType string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotMethod = r.Method
		gotURI = r.RequestURI
		gotBody = string(body)
		gotContentType = r.Header.Get("Content-Type")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	consumer := &ClickHouseQoeConsumer{
		insertURL: QoeInsertURL(server.URL),
		client:    server.Client(),
	}
	rows := []QoeMetricRow{
		{ResourceID: "vid-1", CdnProvider: "aliyun", TimestampMs: 1_700_000_000_000},
		{ResourceID: "vid-2", CdnProvider: "tencent", TimestampMs: 1_700_000_001_000},
	}
	if err := consumer.WriteRows(context.Background(), rows); err != nil {
		t.Fatalf("WriteRows failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotMethod != http.MethodPost {
		t.Fatalf("method = %s, want POST", gotMethod)
	}
	wantURI := "/?query=INSERT%20INTO%20qoe_player_metrics%20FORMAT%20JSONEachRow"
	if gotURI != wantURI {
		t.Fatalf("request URI = %q, want %q", gotURI, wantURI)
	}
	if gotContentType != "application/json" {
		t.Fatalf("content-type = %q", gotContentType)
	}
	lines := strings.Split(strings.TrimSpace(gotBody), "\n")
	if len(lines) != 2 {
		t.Fatalf("body lines = %d, want 2: %s", len(lines), gotBody)
	}

	errServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "clickhouse down", http.StatusInternalServerError)
	}))
	defer errServer.Close()
	badConsumer := &ClickHouseQoeConsumer{insertURL: QoeInsertURL(errServer.URL), client: errServer.Client()}
	if err := badConsumer.WriteRows(context.Background(), rows); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("expected clickhouse 500 error, got %v", err)
	}
}

func TestRealKafkaBatchProducer_RequiresBrokers(t *testing.T) {
	p := NewRealKafkaBatchProducerWithBrokers(nil)
	err := p.ProduceQoeBatch(context.Background(), "qoe.player.metrics", []*qoev1.QoeEvent{{
		ResourceId: "vid-1", CdnProvider: "aliyun",
	}})
	if err == nil || !strings.Contains(err.Error(), "KAFKA_BROKERS") {
		t.Fatalf("expected KAFKA_BROKERS error, got %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}
}

func TestClickHouseQoeConsumer_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run ClickHouse integration test")
	}
	baseURL := strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_URL"))
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8123"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	resourceID := "qoe_it_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	consumer := &ClickHouseQoeConsumer{
		insertURL: QoeInsertURL(baseURL),
		client:    &http.Client{Timeout: 5 * time.Second},
	}
	now := time.Now().UnixMilli()
	if err := consumer.WriteRows(context.Background(), []QoeMetricRow{{
		EventTime:   time.UnixMilli(now).UTC().Format("2006-01-02 15:04:05.000"),
		SessionID:   "it_sess",
		ResourceID:  resourceID,
		UserUID:     "it_user",
		CdnProvider: "aliyun",
		Region:      "cn-east",
		TTFFMs:      321,
		TimestampMs: now,
	}}); err != nil {
		t.Fatalf("WriteRows to local ClickHouse failed: %v", err)
	}
	defer func() {
		query := "ALTER TABLE qoe_player_metrics DELETE WHERE resource_id = '" + resourceID + "' SETTINGS mutations_sync = 1"
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/?query="+url.QueryEscape(query), nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	query := "SELECT count() FROM qoe_player_metrics WHERE resource_id = '" + resourceID + "'"
	resp, err := http.Get(baseURL + "/?query=" + url.QueryEscape(query))
	if err != nil {
		t.Fatalf("ClickHouse query failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if strings.TrimSpace(string(body)) != "1" {
		t.Fatalf("ClickHouse count = %q, want 1", strings.TrimSpace(string(body)))
	}
}

func TestQoeKafkaProducerAndClickHouseConsumer_Integration(t *testing.T) {
	if os.Getenv("RUN_INTEGRATION_TESTS") != "1" {
		t.Skip("set RUN_INTEGRATION_TESTS=1 to run Kafka/ClickHouse integration test")
	}
	brokers := ParseKafkaBrokers(os.Getenv("KAFKA_BROKERS"))
	if len(brokers) == 0 {
		brokers = []string{"127.0.0.1:9092"}
	}
	baseURL := strings.TrimSpace(os.Getenv("CLICKHOUSE_HTTP_URL"))
	if baseURL == "" {
		baseURL = "http://127.0.0.1:8123"
	}
	baseURL = strings.TrimRight(baseURL, "/")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resourceID := "qoe_kafka_it_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	defer func() {
		query := "ALTER TABLE qoe_player_metrics DELETE WHERE resource_id = '" + resourceID + "' SETTINGS mutations_sync = 1"
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/?query="+url.QueryEscape(query), nil)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	producer := NewRealKafkaBatchProducerWithBrokers(brokers)
	defer func() { _ = producer.Close() }()
	now := time.Now().UnixMilli()
	if err := producer.ProduceQoeBatch(ctx, "qoe.player.metrics", []*qoev1.QoeEvent{{
		SessionId:   "it_sess",
		ResourceId:  resourceID,
		UserUid:     "it_user",
		CdnProvider: "aliyun",
		Region:      "cn-east",
		TtffMs:      456,
		TimestampMs: now,
	}}); err != nil {
		t.Fatalf("ProduceQoeBatch failed: %v", err)
	}
	group := "qoe-it-group-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	consumer, err := NewClickHouseQoeConsumer(baseURL, brokers, group)
	if err != nil {
		t.Fatalf("NewClickHouseQoeConsumer failed: %v", err)
	}
	runCtx, runCancel := context.WithCancel(ctx)
	defer runCancel()
	go func() { _ = consumer.Start(runCtx) }()
	defer func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = consumer.Stop(stopCtx)
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		query := "SELECT count() FROM qoe_player_metrics WHERE resource_id = '" + resourceID + "'"
		resp, err := http.Get(baseURL + "/?query=" + url.QueryEscape(query))
		if err == nil {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if strings.TrimSpace(string(body)) == "1" {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for qoe consumer to insert into ClickHouse (err=%v)", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

type offsetReader struct {
	next      int64
	committed []int64
	cancel    context.CancelFunc
}

func (r *offsetReader) FetchMessage(ctx context.Context) (kafka.Message, error) {
	r.next++
	data, _ := json.Marshal(QoeMetricRow{ResourceID: fmt.Sprintf("vid%d", r.next), CdnProvider: "test"})
	return kafka.Message{Offset: r.next, Value: data}, nil
}
func (r *offsetReader) CommitMessages(ctx context.Context, msgs ...kafka.Message) error {
	r.committed = append(r.committed, msgs[0].Offset)
	if len(r.committed) == 2 {
		r.cancel()
	}
	return nil
}
func (r *offsetReader) Close() error { return nil }

func TestRetryBeforeNextOffset(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	r := &offsetReader{cancel: cancel}
	var mu sync.Mutex
	var ids []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var row QoeMetricRow
		if err := json.NewDecoder(req.Body).Decode(&row); err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		ids = append(ids, row.ResourceID)
		if len(ids) == 1 {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	c := &ClickHouseQoeConsumer{reader: r, insertURL: srv.URL, client: srv.Client()}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(ids, ",") != "vid1,vid1,vid2" || fmt.Sprint(r.committed) != "[1 2]" {
		t.Fatal(ids, r.committed)
	}
}
