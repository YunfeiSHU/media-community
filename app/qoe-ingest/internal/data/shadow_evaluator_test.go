package data_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	gslbv1 "github.com/media-project/media-project/api/gslb/v1"
	"github.com/media-project/media-project/app/qoe-ingest/internal/data"
)

type sharedTestLease struct {
	mu    sync.Mutex
	owner string
}

func (l *sharedTestLease) Acquire(_ context.Context, owner string, _ time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.owner == "" || l.owner == owner {
		l.owner = owner
		return true, nil
	}
	return false, nil
}

func (l *sharedTestLease) Release(_ context.Context, owner string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.owner == owner {
		l.owner = ""
	}
	return nil
}

type captureUpdater struct {
	mu   sync.Mutex
	reqs []*gslbv1.UpdateCdnHealthRequest
}

func (u *captureUpdater) UpdateCdnHealth(_ context.Context, req *gslbv1.UpdateCdnHealthRequest) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.reqs = append(u.reqs, req)
	return nil
}

func TestClickHouseShadowEvaluator_SingleLeaderAndShadowToCanaryToggle(t *testing.T) {
	chStub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(
			`{"cdn_provider":"aliyun","region":"cn-east","media_type":"live","sessions":42,"resources":4,"observed_ms":60000,"stall_ratio":0.08,"error_ratio":0.01,"coverage":"observe"}` + "\n" +
				`{"cdn_provider":"tencent","region":"cn-east","media_type":"live","sessions":5,"resources":1,"observed_ms":5000,"stall_ratio":0.20,"error_ratio":0.10,"coverage":"insufficient"}` + "\n",
		))
	}))
	defer chStub.Close()

	lease := &sharedTestLease{}
	updaterA := &captureUpdater{}
	updaterB := &captureUpdater{}

	podA := data.NewClickHouseShadowEvaluator(chStub.URL, lease, updaterA).WithOwnerID("pod-a").WithHTTPClient(chStub.Client())
	podB := data.NewClickHouseShadowEvaluator(chStub.URL, lease, updaterB).WithOwnerID("pod-b").WithHTTPClient(chStub.Client())

	// Shadow mode (default): Pod A observes 1 eligible row, forwards 0; Pod B stands by without lease.
	obsA, fwdA, err := podA.EvaluateOnce(context.Background())
	if err != nil || obsA != 1 || fwdA != 0 {
		t.Fatalf("Pod A shadow eval = (%d,%d,%v), want (1,0,nil)", obsA, fwdA, err)
	}
	obsB, fwdB, err := podB.EvaluateOnce(context.Background())
	if err != nil || obsB != 0 || fwdB != 0 {
		t.Fatalf("Pod B standby eval = (%d,%d,%v), want (0,0,nil)", obsB, fwdB, err)
	}

	// Enable canary auto-degrade switch on leader Pod A: forwards eligible row to GSLB.
	podA.SetAutoDegradeEnabled(true)
	obsA, fwdA, err = podA.EvaluateOnce(context.Background())
	if err != nil || obsA != 1 || fwdA != 1 {
		t.Fatalf("Pod A active eval = (%d,%d,%v), want (1,1,nil)", obsA, fwdA, err)
	}
	if len(updaterA.reqs) != 1 || updaterA.reqs[0].GetProvider() != "aliyun" || updaterA.reqs[0].GetRegion() != "cn-east" || !updaterA.reqs[0].GetDegraded() {
		t.Fatalf("unexpected forwarded GSLB requests: %+v", updaterA.reqs)
	}
}
