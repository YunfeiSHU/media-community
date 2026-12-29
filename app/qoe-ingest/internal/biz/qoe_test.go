package biz_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	qoev1 "github.com/media-project/media-project/api/qoe/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/biz"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
)

type recordingGslbUpdater struct {
	mu       sync.Mutex
	requests []*gslbv1.UpdateCdnHealthRequest
}

func (u *recordingGslbUpdater) UpdateCdnHealth(_ context.Context, req *gslbv1.UpdateCdnHealthRequest) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.requests = append(u.requests, req)
	return nil
}

func (u *recordingGslbUpdater) Requests() []*gslbv1.UpdateCdnHealthRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]*gslbv1.UpdateCdnHealthRequest, 0, len(u.requests))
	for _, req := range u.requests {
		out = append(out, &gslbv1.UpdateCdnHealthRequest{
			Provider:  req.GetProvider(),
			Region:    req.GetRegion(),
			StallRate: req.GetStallRate(),
			ErrorRate: req.GetErrorRate(),
			Degraded:  req.GetDegraded(),
		})
	}
	return out
}

func TestReportQoeBatch_CleansDirtyEventsAndPublishesKafkaBatch(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	producer := data.NewMemoryKafkaBatchProducer()
	updater := &recordingGslbUpdater{}
	evaluator := biz.NewQoeHealthEvaluator(updater).WithClock(func() time.Time { return now })
	uc := biz.NewQoeUsecase(producer, evaluator).WithClock(func() time.Time { return now })

	raw := []*qoev1.QoeEvent{
		{
			SessionId:       " sess-1 ",
			ResourceId:      " vid-1 ",
			UserUid:         " u-1 ",
			CdnProvider:     " aliyun ",
			Region:          " cn-east ",
			Isp:             " telecom ",
			PlayerKernel:    " shaka ",
			Codec:           " h264 ",
			TtffMs:          -120,
			StallCount:      -2,
			StallDurationMs: -350,
			ErrorCode:       -9,
			SwitchedCdn:     true,
			TimestampMs:     0,
		},
		{
			ResourceId:  "",
			CdnProvider: "tencent",
		},
		{
			ResourceId:  "vid-2",
			CdnProvider: "   ",
		},
		nil,
		{
			ResourceId:  "vid-3",
			CdnProvider: "tencent",
			Region:      "cn-south",
			TtffMs:      800,
			TimestampMs: now.Add(-time.Second).UnixMilli(),
		},
	}

	resp, err := uc.ReportQoeBatch(context.Background(), &qoev1.ReportQoeBatchRequest{Events: raw})
	if err != nil {
		t.Fatalf("ReportQoeBatch failed: %v", err)
	}
	if resp.GetAccepted() != 2 {
		t.Fatalf("accepted = %d, want 2", resp.GetAccepted())
	}

	batches := producer.Batches()
	if len(batches) != 1 {
		t.Fatalf("kafka batches = %d, want 1", len(batches))
	}
	if biz.QoeMetricsTopic != "qoe.player.metrics" {
		t.Fatalf("QoeMetricsTopic = %q, want qoe.player.metrics", biz.QoeMetricsTopic)
	}
	if batches[0].Topic != biz.QoeMetricsTopic {
		t.Fatalf("kafka topic = %q, want %q", batches[0].Topic, biz.QoeMetricsTopic)
	}
	if len(batches[0].Events) != 2 || producer.Count() != 2 {
		t.Fatalf("kafka events = %d, want 2", producer.Count())
	}

	first := batches[0].Events[0]
	if first.GetResourceId() != "vid-1" || first.GetCdnProvider() != "aliyun" || first.GetSessionId() != "sess-1" {
		t.Fatalf("unexpected trimmed identifiers: %+v", first)
	}
	if first.GetTtffMs() != 0 || first.GetStallCount() != 0 || first.GetStallDurationMs() != 0 || first.GetErrorCode() != 0 {
		t.Fatalf("negative fields were not clamped to zero: %+v", first)
	}
	if first.GetTimestampMs() != now.UnixMilli() {
		t.Fatalf("missing timestamp = %d, want %d", first.GetTimestampMs(), now.UnixMilli())
	}
	if !first.GetSwitchedCdn() {
		t.Fatalf("switched_cdn was not preserved")
	}
	second := batches[0].Events[1]
	if second.GetResourceId() != "vid-3" || second.GetTimestampMs() != now.Add(-time.Second).UnixMilli() {
		t.Fatalf("valid timestamp was not preserved: %+v", second)
	}
	if second.GetTtffMs() != 800 {
		t.Fatalf("ttff_ms = %d, want 800", second.GetTtffMs())
	}

	// An all-dirty batch is accepted with zero events and publishes nothing.
	resp, err = uc.ReportQoeBatch(context.Background(), &qoev1.ReportQoeBatchRequest{Events: []*qoev1.QoeEvent{
		{ResourceId: "only-resource"},
	}})
	if err != nil {
		t.Fatalf("all-dirty batch failed: %v", err)
	}
	if resp.GetAccepted() != 0 || producer.Count() != 2 {
		t.Fatalf("all-dirty batch accepted=%d kafka=%d, want 0/2", resp.GetAccepted(), producer.Count())
	}
}

func TestQoeHealthEvaluator_DegradeWithinWindowAndRecover(t *testing.T) {
	var clockMu sync.Mutex
	now := time.UnixMilli(1_700_000_000_000)
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(t time.Time) {
		clockMu.Lock()
		now = t
		clockMu.Unlock()
	}

	updater := &recordingGslbUpdater{}
	evaluator := biz.NewQoeHealthEvaluator(updater).WithClock(clock)
	uc := biz.NewQoeUsecase(data.NewMemoryKafkaBatchProducer(), evaluator).WithClock(clock)

	seq := 0
	report := func(count int, stalled bool) {
		t.Helper()
		events := make([]*qoev1.QoeEvent, 0, count)
		for i := 0; i < count; i++ {
			seq++
			event := &qoev1.QoeEvent{
				SessionId:   fmt.Sprint(seq),
				ResourceId:  "vid-1",
				CdnProvider: "aliyun",
				Region:      "cn-east",
				TimestampMs: clock().UnixMilli(),
			}
			if stalled {
				event.StallCount = 1
				event.StallDurationMs = 500
			}
			events = append(events, event)
		}
		resp, err := uc.ReportQoeBatch(context.Background(), &qoev1.ReportQoeBatchRequest{Events: events})
		if err != nil {
			t.Fatalf("ReportQoeBatch failed: %v", err)
		}
		if int(resp.GetAccepted()) != count {
			t.Fatalf("accepted = %d, want %d", resp.GetAccepted(), count)
		}
	}

	// Below the minimum sample threshold (19 < 20): never degrade.
	report(19, true)
	if len(updater.Requests()) != 0 || evaluator.IsDegraded("aliyun", "cn-east") {
		t.Fatalf("evaluator must not degrade below min samples")
	}

	// Reaching 20 samples with stall_rate=1.0 > 0.05 immediately degrades.
	report(1, true)
	requests := updater.Requests()
	if len(requests) != 1 {
		t.Fatalf("degrade callbacks = %d, want 1", len(requests))
	}
	if !requests[0].GetDegraded() || requests[0].GetProvider() != "aliyun" || requests[0].GetRegion() != "cn-east" {
		t.Fatalf("unexpected degrade callback: %+v", requests[0])
	}
	if requests[0].GetStallRate() <= 0.05 {
		t.Fatalf("stall_rate = %v, want > 0.05", requests[0].GetStallRate())
	}
	if !evaluator.IsDegraded("aliyun", "cn-east") {
		t.Fatalf("aliyun/cn-east should be degraded")
	}

	// Continuously bad samples must not spam duplicate degrade callbacks.
	report(5, true)
	if len(updater.Requests()) != 1 {
		t.Fatalf("duplicate degrade callbacks = %d, want 1", len(updater.Requests()))
	}

	// Slide the 3-minute window forward and report healthy samples: auto-recover.
	setNow(clock().Add(3*time.Minute + time.Second))
	report(20, false)
	requests = updater.Requests()
	if len(requests) != 2 {
		t.Fatalf("recover callbacks = %d, want 2", len(requests))
	}
	last := requests[1]
	if last.GetDegraded() {
		t.Fatalf("expected degraded=false on recovery, got %+v", last)
	}
	if last.GetProvider() != "aliyun" || last.GetRegion() != "cn-east" {
		t.Fatalf("unexpected recovery provider/region: %+v", last)
	}
	if last.GetStallRate() != 0 || last.GetErrorRate() != 0 {
		t.Fatalf("recovery rates = stall %v error %v, want 0/0", last.GetStallRate(), last.GetErrorRate())
	}
	if evaluator.IsDegraded("aliyun", "cn-east") {
		t.Fatalf("aliyun/cn-east should have recovered")
	}
}

func TestQoeHealthEvaluator_ThresholdBoundaries(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	clock := func() time.Time { return now }

	t.Run("stall_rate exactly 5 percent does not degrade", func(t *testing.T) {
		updater := &recordingGslbUpdater{}
		evaluator := biz.NewQoeHealthEvaluator(updater).WithClock(clock)
		events := make([]*qoev1.QoeEvent, 0, 20)
		for i := 0; i < 20; i++ {
			ev := &qoev1.QoeEvent{SessionId: fmt.Sprint(i),
				ResourceId:  "vid-1",
				CdnProvider: "aliyun",
				Region:      "cn-east",
				TimestampMs: now.UnixMilli(),
			}
			if i == 0 {
				ev.StallCount = 1
			}
			events = append(events, ev)
		}
		if err := evaluator.RecordBatch(context.Background(), events); err != nil {
			t.Fatalf("RecordBatch failed: %v", err)
		}
		if len(updater.Requests()) != 0 {
			t.Fatalf("stall_rate=0.05 must not degrade (strict > 0.05), got %+v", updater.Requests())
		}
	})

	t.Run("error_rate above 2 percent degrades", func(t *testing.T) {
		updater := &recordingGslbUpdater{}
		evaluator := biz.NewQoeHealthEvaluator(updater).WithClock(clock)
		events := make([]*qoev1.QoeEvent, 0, 20)
		for i := 0; i < 20; i++ {
			ev := &qoev1.QoeEvent{SessionId: fmt.Sprint(i),
				ResourceId:  "vid-1",
				CdnProvider: "tencent",
				Region:      "cn-south",
				TimestampMs: now.UnixMilli(),
			}
			if i == 0 {
				ev.ErrorCode = 503
			}
			events = append(events, ev)
		}
		if err := evaluator.RecordBatch(context.Background(), events); err != nil {
			t.Fatalf("RecordBatch failed: %v", err)
		}
		requests := updater.Requests()
		if len(requests) != 1 || !requests[0].GetDegraded() {
			t.Fatalf("error_rate=0.05 should degrade, got %+v", requests)
		}
		if requests[0].GetErrorRate() <= 0.02 {
			t.Fatalf("error_rate = %v, want > 0.02", requests[0].GetErrorRate())
		}
	})
}

func TestClickHouseQoeDDLCompliance(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "migrations", "clickhouse", "001_qoe_metrics.sql")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read ClickHouse DDL failed: %v", err)
	}
	ddl := string(raw)
	lower := strings.ToLower(ddl)

	required := []string{
		"create table if not exists qoe_player_metrics",
		"engine = mergetree",
		"partition by toyyyymmdd(event_time)",
		"ttl todatetime(event_time) + interval 30 day",
		"resource_id",
		"cdn_provider",
		"ttff_ms",
		"stall_count",
		"stall_duration_ms",
		"error_code",
		"create materialized view if not exists mv_qoe_cdn_1m",
		"toStartOfMinute(event_time)",
		"engine = aggregatingmergetree",
		"quantilestate(0.95)(ttff_ms)",
		"avgstate(ttff_ms)",
		"sample_count",
		"stall_samples",
		"error_samples",
		"stall_rate",
		"error_rate",
		"quantilemerge(0.95)(ttff_p95_state)",
		"avgmerge(ttff_avg_state)",
	}
	for _, needle := range required {
		if !strings.Contains(lower, strings.ToLower(needle)) {
			t.Fatalf("ClickHouse DDL missing required clause/column %q", needle)
		}
	}

	// mv_qoe_cdn_1m must aggregate by all reviewed dimensions.
	mvStart := strings.Index(lower, "create materialized view if not exists mv_qoe_cdn_1m")
	if mvStart < 0 {
		t.Fatalf("mv_qoe_cdn_1m definition not found")
	}
	mvTail := lower[mvStart:]
	for _, dim := range []string{"cdn_provider", "region", "isp", "player_kernel", "codec"} {
		if !strings.Contains(mvTail, dim) {
			t.Fatalf("mv_qoe_cdn_1m missing aggregation dimension %q", dim)
		}
	}
	groupIdx := strings.Index(mvTail, "group by")
	if groupIdx < 0 {
		t.Fatalf("mv_qoe_cdn_1m missing GROUP BY")
	}
	groupClause := mvTail[groupIdx:]
	for _, dim := range []string{"cdn_provider", "region", "isp", "player_kernel", "codec"} {
		if !strings.Contains(groupClause, dim) {
			t.Fatalf("mv_qoe_cdn_1m GROUP BY missing dimension %q", dim)
		}
	}
}

func TestQoeIngest_NoPostgresDriverOrSQLImport(t *testing.T) {
	root := filepath.Join("..", "..")
	forbidden := []string{
		`"github.com/jackc/pgx`,
		`"database/sql"`,
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, forbiddenImport := range forbidden {
			if strings.Contains(string(content), forbiddenImport) {
				t.Fatalf("qoe-ingest must never connect to PostgreSQL; found %s in %s", forbiddenImport, path)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan qoe-ingest sources failed: %v", err)
	}
}

func TestQualityCommitAndReplay(t *testing.T) {
	ctx := context.Background()
	e := biz.NewQoeHealthEvaluator(&recordingGslbUpdater{})
	req := &qoev1.ReportQoeBatchRequest{}
	row := &qoev1.QoeEvent{SessionId: "one", ResourceId: "live:x", Region: "east", CdnProvider: "local", ErrorCode: 1}
	for i := 0; i < 20; i++ {
		req.Events = append(req.Events, row)
	}
	if _, err := biz.NewQoeUsecase(nil, e).ReportQoeBatch(ctx, req); err == nil {
		t.Fatal("missing producer")
	}
	if _, ok := e.Stats("local", "east"); ok {
		t.Fatal("uncommitted event evaluated")
	}
	p := data.NewMemoryKafkaBatchProducer()
	u := biz.NewQoeUsecase(p, e)
	if _, err := u.ReportQoeBatch(ctx, req); err != nil {
		t.Fatal(err)
	}
	if s, _ := e.Stats("local", "east"); s.Samples != 1 || s.Degraded {
		t.Fatal(s)
	}
	row.Kind = "interval"
	row.PlayMs = 9200
	row.StallDurationMs = 800
	row.EventId = "a"
	for i := 0; i < 2; i++ {
		resp, err := u.ReportQoeBatch(ctx, req)
		if err != nil || resp.Accepted != 1 {
			t.Fatal(resp, err)
		}
	}
	out, err := p.ReadRoomQuality(ctx, "live:x", 0, time.Now().UnixMilli())
	if err != nil || out.Sessions != 1 || out.Errors != 1 || out.PlayMs != 9200 || out.StallMs != 800 {
		t.Fatal(out, err)
	}
}
