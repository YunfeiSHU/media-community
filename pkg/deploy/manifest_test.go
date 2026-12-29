package deploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/media-project/media-project/pkg/media/temporalcfg"
	"gopkg.in/yaml.v3"
)

const expectedTemporalNamespace = "vod-pipeline"

type manifestDoc struct {
	File string
	Doc  map[string]any
}

type deployArtifacts struct {
	root     string
	yamlDocs []manifestDoc
	rawYAML  map[string]string
	jsonDocs map[string]map[string]any
}

func loadDeployArtifacts(t *testing.T) *deployArtifacts {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("failed to resolve test file path")
	}
	root := filepath.Join(filepath.Dir(thisFile), "..", "..", "deploy")
	absRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("resolve deploy root: %v", err)
	}
	if st, err := os.Stat(absRoot); err != nil || !st.IsDir() {
		t.Fatalf("deploy directory not found at %s: %v", absRoot, err)
	}

	var files []string
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		t.Fatalf("walk deploy directory: %v", err)
	}
	sort.Strings(files)

	out := &deployArtifacts{
		root:     absRoot,
		rawYAML:  make(map[string]string),
		jsonDocs: make(map[string]map[string]any),
	}
	for _, path := range files {
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			t.Fatalf("rel path for %s: %v", path, err)
		}
		rel = filepath.ToSlash(rel)
		switch strings.ToLower(filepath.Ext(path)) {
		case ".yaml", ".yml":
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			out.rawYAML[rel] = string(data)
			docs := decodeYAMLDocs(t, rel, data)
			if len(docs) == 0 {
				t.Fatalf("%s contains no YAML documents", rel)
			}
			for _, doc := range docs {
				out.yamlDocs = append(out.yamlDocs, manifestDoc{File: rel, Doc: doc})
			}
		case ".json":
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read %s: %v", rel, err)
			}
			var parsed any
			if err := json.Unmarshal(data, &parsed); err != nil {
				t.Fatalf("invalid JSON in %s: %v", rel, err)
			}
			obj, ok := parsed.(map[string]any)
			if !ok {
				t.Fatalf("%s: expected top-level JSON object, got %T", rel, parsed)
			}
			out.jsonDocs[rel] = obj
		}
	}
	return out
}

func decodeYAMLDocs(t *testing.T, rel string, data []byte) []map[string]any {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var docs []map[string]any
	for {
		var raw any
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("invalid YAML in %s: %v", rel, err)
		}
		if raw == nil {
			continue
		}
		normalized := normalizeYAML(raw)
		doc, ok := normalized.(map[string]any)
		if !ok {
			t.Fatalf("%s: expected YAML mapping document, got %T", rel, normalized)
		}
		docs = append(docs, doc)
	}
	return docs
}

func normalizeYAML(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[k] = normalizeYAML(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(typed))
		for k, val := range typed {
			out[fmt.Sprint(k)] = normalizeYAML(val)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, val := range typed {
			out[i] = normalizeYAML(val)
		}
		return out
	default:
		return v
	}
}

func lookup(v any, keys ...string) (any, bool) {
	cur := v
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

func toInt(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case uint64:
		return int(n), true
	case float64:
		if float64(int(n)) == n {
			return int(n), true
		}
	}
	return 0, false
}

func docsOfKind(docs []manifestDoc, kind string) []manifestDoc {
	var out []manifestDoc
	for _, d := range docs {
		if k, _ := lookup(d.Doc, "kind"); k == kind {
			out = append(out, d)
		}
	}
	return out
}

func findNamedDoc(docs []manifestDoc, kind, name string) (manifestDoc, bool) {
	for _, d := range docs {
		if k, _ := lookup(d.Doc, "kind"); k != kind {
			continue
		}
		if n, _ := lookup(d.Doc, "metadata", "name"); n == name {
			return d, true
		}
	}
	return manifestDoc{}, false
}

func docsInFile(docs []manifestDoc, file string) []manifestDoc {
	var out []manifestDoc
	for _, d := range docs {
		if d.File == file {
			out = append(out, d)
		}
	}
	return out
}

func TestDeployYAMLAndJSONSyntax(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	required := []string{
		"k8s/media-platform/Chart.yaml",
		"k8s/media-platform/values.yaml",
		"k8s/media-platform/templates/biz-services.yaml",
		"k8s/media-platform/templates/media-edge.yaml",
		"k8s/media-platform/templates/gpu-workers-keda.yaml",
		"apisix/routes.yaml",
		"monitoring/alerts.yaml",
		"monitoring/grafana-qoe-dashboard.json",
	}
	for _, rel := range required {
		if _, ok := artifacts.rawYAML[rel]; ok {
			continue
		}
		if _, ok := artifacts.jsonDocs[rel]; ok {
			continue
		}
		t.Fatalf("required deploy manifest missing or unparsed: %s", rel)
	}
	if len(artifacts.yamlDocs) == 0 {
		t.Fatal("no Kubernetes YAML documents were parsed")
	}
	dashboard, ok := artifacts.jsonDocs["monitoring/grafana-qoe-dashboard.json"]
	if !ok {
		t.Fatal("Grafana dashboard JSON was not loaded")
	}
	if title, _ := lookup(dashboard, "title"); title == "" {
		t.Fatal("Grafana dashboard is missing a non-empty title")
	}
	panels, ok := lookup(dashboard, "panels")
	if !ok {
		t.Fatal("Grafana dashboard is missing panels")
	}
	panelList, ok := panels.([]any)
	if !ok || len(panelList) < 8 {
		t.Fatalf("expected at least 8 Grafana panels, got %T (%v)", panels, panels)
	}
}

func TestThreeNodePoolsAndAffinity(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	valuesDocs := docsInFile(artifacts.yamlDocs, "k8s/media-platform/values.yaml")
	if len(valuesDocs) == 0 {
		t.Fatal("values.yaml did not yield a document")
	}
	poolsAny, ok := lookup(valuesDocs[0].Doc, "nodePools")
	if !ok {
		t.Fatal("values.yaml missing nodePools")
	}
	pools, ok := poolsAny.(map[string]any)
	if !ok {
		t.Fatalf("values.yaml nodePools is not a map: %T", poolsAny)
	}
	expectedPools := []string{"cpu-general", "media-high-network", "gpu-nvenc"}
	for _, pool := range expectedPools {
		if _, ok := pools[pool]; !ok {
			t.Fatalf("values.yaml nodePools missing %q", pool)
		}
	}

	seenSelections := map[string]bool{}
	for _, doc := range docsOfKind(artifacts.yamlDocs, "Deployment") {
		name, _ := lookup(doc.Doc, "metadata", "name")
		selectorAny, ok := lookup(doc.Doc, "spec", "template", "spec", "nodeSelector")
		if !ok {
			t.Fatalf("deployment %v missing nodeSelector", name)
		}
		selector, ok := selectorAny.(map[string]any)
		if !ok {
			t.Fatalf("deployment %v nodeSelector is not a map", name)
		}
		pool, _ := selector["media.example.com/node-pool"].(string)
		if pool == "" {
			t.Fatalf("deployment %v missing media.example.com/node-pool nodeSelector", name)
		}
		if _, ok := pools[pool]; !ok {
			t.Fatalf("deployment %v selects unknown node pool %q", name, pool)
		}
		seenSelections[pool] = true
		if !hasNodeAffinityPool(doc.Doc, pool) {
			t.Fatalf("deployment %v missing nodeAffinity for pool %q", name, pool)
		}
	}
	for _, pool := range expectedPools {
		if !seenSelections[pool] {
			t.Fatalf("no Deployment targets node pool %q", pool)
		}
	}
}

func hasNodeAffinityPool(doc map[string]any, pool string) bool {
	termsAny, ok := lookup(doc, "spec", "template", "spec", "affinity", "nodeAffinity",
		"requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	if !ok {
		return false
	}
	terms, ok := termsAny.([]any)
	if !ok {
		return false
	}
	for _, termAny := range terms {
		exprsAny, ok := lookup(termAny, "matchExpressions")
		if !ok {
			continue
		}
		exprs, ok := exprsAny.([]any)
		if !ok {
			continue
		}
		for _, exprAny := range exprs {
			key, _ := lookup(exprAny, "key")
			if key != "media.example.com/node-pool" {
				continue
			}
			valsAny, _ := lookup(exprAny, "values")
			vals, _ := valsAny.([]any)
			for _, v := range vals {
				if v == pool {
					return true
				}
			}
			if valsAny == nil && pool == "" {
				return true
			}
		}
	}
	return false
}

func TestBizServicesDeploymentServiceHPA(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/biz-services.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)
	services := []string{"bff-web", "media-vod", "live-ctrl", "gslb-cdn", "drm-license", "interact", "qoe-ingest"}
	for _, name := range services {
		dep, ok := findNamedDoc(docs, "Deployment", name)
		if !ok {
			t.Fatalf("biz-services.yaml missing Deployment %s", name)
		}
		graceAny, ok := lookup(dep.Doc, "spec", "template", "spec", "terminationGracePeriodSeconds")
		if !ok {
			t.Fatalf("Deployment %s missing terminationGracePeriodSeconds", name)
		}
		grace, ok := toInt(graceAny)
		if !ok || grace != 30 {
			t.Fatalf("Deployment %s terminationGracePeriodSeconds = %v, want 30", name, graceAny)
		}
		selectorAny, ok := lookup(dep.Doc, "spec", "template", "spec", "nodeSelector")
		if !ok {
			t.Fatalf("Deployment %s missing nodeSelector", name)
		}
		selector, _ := selectorAny.(map[string]any)
		if selector["media.example.com/node-pool"] != "cpu-general" {
			t.Fatalf("Deployment %s must target cpu-general node pool", name)
		}
		if _, ok := findNamedDoc(docs, "Service", name); !ok {
			t.Fatalf("biz-services.yaml missing Service %s", name)
		}
		if _, ok := findNamedDoc(docs, "HorizontalPodAutoscaler", name); !ok {
			t.Fatalf("biz-services.yaml missing HorizontalPodAutoscaler %s", name)
		}
	}
}

func TestLiveCtrlWebhookNetworkPolicyAndNoInsecureEnv(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/biz-services.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)

	netpol, ok := findNamedDoc(docs, "NetworkPolicy", "live-ctrl-webhook-ingress")
	if !ok {
		t.Fatal("biz-services.yaml missing NetworkPolicy live-ctrl-webhook-ingress")
	}
	if name, _ := lookup(netpol.Doc, "spec", "podSelector", "matchLabels", "app.kubernetes.io/name"); name != "live-ctrl" {
		t.Fatalf("live-ctrl-webhook-ingress podSelector must select live-ctrl, got %v", name)
	}
	policyTypesAny, ok := lookup(netpol.Doc, "spec", "policyTypes")
	if !ok {
		t.Fatal("live-ctrl-webhook-ingress missing spec.policyTypes")
	}
	policyTypes, _ := policyTypesAny.([]any)
	if !sliceContainsString(policyTypes, "Ingress") {
		t.Fatalf("live-ctrl-webhook-ingress policyTypes = %v, want Ingress", policyTypes)
	}
	ingressAny, ok := lookup(netpol.Doc, "spec", "ingress")
	if !ok {
		t.Fatal("live-ctrl-webhook-ingress missing spec.ingress")
	}
	ingress, ok := ingressAny.([]any)
	if !ok || len(ingress) == 0 {
		t.Fatalf("live-ctrl-webhook-ingress spec.ingress must be a non-empty list, got %T", ingressAny)
	}

	allowedFromNames := map[string]bool{}
	port8090Restricted := false
	unrestrictedPorts := map[int]bool{}
	for _, ruleAny := range ingress {
		rule, ok := ruleAny.(map[string]any)
		if !ok {
			t.Fatalf("ingress rule is not an object: %T", ruleAny)
		}
		ports, _ := lookup(rule, "ports")
		portList, _ := ports.([]any)
		rulePorts := map[int]bool{}
		for _, portAny := range portList {
			p, _ := lookup(portAny, "port")
			if n, ok := toInt(p); ok {
				rulePorts[n] = true
			}
		}
		_, hasFrom := rule["from"]
		if !hasFrom {
			for port := range rulePorts {
				unrestrictedPorts[port] = true
			}
		}
		if !rulePorts[8090] {
			continue
		}
		if !hasFrom {
			t.Fatal("NetworkPolicy must not allow unrestricted ingress on port 8090")
		}
		fromAny, _ := rule["from"]
		fromList, ok := fromAny.([]any)
		if !ok || len(fromList) != 1 {
			t.Fatalf("port 8090 ingress must have exactly one from peer selector, got %v", fromAny)
		}
		fromPeer, ok := fromList[0].(map[string]any)
		if !ok {
			t.Fatalf("port 8090 from peer is not an object: %T", fromList[0])
		}
		exprsAny, ok := lookup(fromPeer, "podSelector", "matchExpressions")
		if !ok {
			t.Fatal("port 8090 from peer missing podSelector.matchExpressions")
		}
		exprs, ok := exprsAny.([]any)
		if !ok || len(exprs) != 1 {
			t.Fatalf("port 8090 podSelector.matchExpressions = %v, want one app name In expression", exprsAny)
		}
		key, _ := lookup(exprs[0], "key")
		operator, _ := lookup(exprs[0], "operator")
		if key != "app.kubernetes.io/name" || operator != "In" {
			t.Fatalf("port 8090 matchExpressions must use app.kubernetes.io/name In, got key=%v operator=%v", key, operator)
		}
		valsAny, _ := lookup(exprs[0], "values")
		vals, _ := valsAny.([]any)
		for _, v := range vals {
			if s, ok := v.(string); ok {
				allowedFromNames[s] = true
			}
		}
		port8090Restricted = true
	}
	if !port8090Restricted {
		t.Fatal("live-ctrl-webhook-ingress missing port 8090 restricted ingress rule")
	}
	for _, want := range []string{"srs-origin", "livekit-sfu"} {
		if !allowedFromNames[want] {
			t.Fatalf("port 8090 ingress must allow %q, got %v", want, allowedFromNames)
		}
	}
	if len(allowedFromNames) != 2 {
		t.Fatalf("port 8090 ingress allowed pods = %v, want exactly srs-origin and livekit-sfu", allowedFromNames)
	}
	for _, port := range []int{9001, 9090} {
		if !unrestrictedPorts[port] {
			t.Fatalf("live-ctrl-webhook-ingress must allow grpc/metrics port %d", port)
		}
	}

	for _, doc := range docsOfKind(artifacts.yamlDocs, "Deployment") {
		env, _, ok := deploymentContainerEnv(doc.Doc)
		if !ok {
			continue
		}
		if _, injected := env["LIVE_WEBHOOK_INSECURE"]; injected {
			name, _ := lookup(doc.Doc, "metadata", "name")
			t.Fatalf("Deployment %v must not inject LIVE_WEBHOOK_INSECURE", name)
		}
	}
	for rel, raw := range artifacts.rawYAML {
		if strings.Contains(raw, "LIVE_WEBHOOK_INSECURE") {
			t.Fatalf("%s must not reference LIVE_WEBHOOK_INSECURE", rel)
		}
	}
}

func sliceContainsString(values []any, target string) bool {
	for _, v := range values {
		if s, ok := v.(string); ok && s == target {
			return true
		}
	}
	return false
}

func TestMediaEdgeHighNetworkDualAZ(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/media-edge.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)
	for _, name := range []string{"srs-origin", "livekit-sfu"} {
		dep, ok := findNamedDoc(docs, "Deployment", name)
		if !ok {
			t.Fatalf("media-edge.yaml missing Deployment %s", name)
		}
		selectorAny, _ := lookup(dep.Doc, "spec", "template", "spec", "nodeSelector")
		selector, _ := selectorAny.(map[string]any)
		if selector["media.example.com/node-pool"] != "media-high-network" {
			t.Fatalf("Deployment %s must target media-high-network pool", name)
		}
		if _, ok := lookup(dep.Doc, "spec", "template", "spec", "affinity", "podAntiAffinity"); !ok {
			t.Fatalf("Deployment %s missing podAntiAffinity", name)
		}
		if !hasNodeAffinityPool(dep.Doc, "media-high-network") {
			t.Fatalf("Deployment %s missing media-high-network nodeAffinity", name)
		}
		if _, ok := findNamedDoc(docs, "Service", name); !ok {
			t.Fatalf("media-edge.yaml missing Service %s", name)
		}
	}
	raw := artifacts.rawYAML[file]
	for _, token := range []string{"1935", "10080", "7881", "50000", "60000", "podAntiAffinity", "zone-a", "zone-b"} {
		if !strings.Contains(raw, token) {
			t.Fatalf("media-edge.yaml missing required token %q", token)
		}
	}
	netpol, ok := findNamedDoc(docs, "NetworkPolicy", "media-edge-ingress")
	if !ok {
		t.Fatal("media-edge.yaml missing media-edge-ingress NetworkPolicy")
	}
	if !hasIngressUDPPortRange(netpol.Doc, 50000, 60000) {
		t.Fatal("media-edge-ingress NetworkPolicy must allow UDP 50000-60000")
	}
}

func hasIngressUDPPortRange(doc map[string]any, start, end int) bool {
	ingressAny, ok := lookup(doc, "spec", "ingress")
	if !ok {
		return false
	}
	ingress, ok := ingressAny.([]any)
	if !ok {
		return false
	}
	for _, ruleAny := range ingress {
		portsAny, _ := lookup(ruleAny, "ports")
		ports, _ := portsAny.([]any)
		for _, portAny := range ports {
			proto, _ := lookup(portAny, "protocol")
			port, _ := lookup(portAny, "port")
			endPort, _ := lookup(portAny, "endPort")
			p, pOK := toInt(port)
			e, eOK := toInt(endPort)
			if proto == "UDP" && pOK && eOK && p == start && e == end {
				return true
			}
		}
	}
	return false
}

func TestGPUWorkersNVENCAndKEDA(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/gpu-workers-keda.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)

	transcode, ok := findNamedDoc(docs, "Deployment", "transcode-worker")
	if !ok {
		t.Fatal("gpu-workers-keda.yaml missing transcode-worker Deployment")
	}
	graceAny, ok := lookup(transcode.Doc, "spec", "template", "spec", "terminationGracePeriodSeconds")
	if !ok {
		t.Fatal("transcode-worker missing terminationGracePeriodSeconds")
	}
	grace, ok := toInt(graceAny)
	if !ok || grace < 300 {
		t.Fatalf("transcode-worker terminationGracePeriodSeconds = %v, want >= 300", graceAny)
	}
	transcodeEnv, _, ok := deploymentContainerEnv(transcode.Doc)
	if !ok {
		t.Fatal("transcode-worker missing container env")
	}
	if got := envValue(transcodeEnv, "TEMPORAL_TASK_QUEUE"); got != temporalcfg.VodTranscodeGPUTaskQueue {
		t.Fatalf("transcode-worker TEMPORAL_TASK_QUEUE = %q, want %q", got, temporalcfg.VodTranscodeGPUTaskQueue)
	}
	if got := envValue(transcodeEnv, "TEMPORAL_NAMESPACE"); got != expectedTemporalNamespace {
		t.Fatalf("transcode-worker TEMPORAL_NAMESPACE = %q, want %q", got, expectedTemporalNamespace)
	}

	for _, name := range []string{"transcode-worker", "livekit-egress"} {
		dep, ok := findNamedDoc(docs, "Deployment", name)
		if !ok {
			t.Fatalf("gpu-workers-keda.yaml missing Deployment %s", name)
		}
		if !depHasGPURequest(dep.Doc, "nvidia.com/gpu", 1) {
			t.Fatalf("Deployment %s must limit nvidia.com/gpu to 1", name)
		}
		selectorAny, _ := lookup(dep.Doc, "spec", "template", "spec", "nodeSelector")
		selector, _ := selectorAny.(map[string]any)
		if selector["media.example.com/node-pool"] != "gpu-nvenc" {
			t.Fatalf("Deployment %s must target gpu-nvenc pool", name)
		}
		if !hasNodeAffinityPool(dep.Doc, "gpu-nvenc") {
			t.Fatalf("Deployment %s missing gpu-nvenc nodeAffinity", name)
		}
		reqTerms := []string{"nvidia-l4", "nvidia-t4"}
		for _, model := range reqTerms {
			if !strings.Contains(fmt.Sprint(dep.Doc), model) {
				t.Fatalf("Deployment %s missing GPU model affinity %q", name, model)
			}
		}
	}

	scaledObjects := docsOfKind(docs, "ScaledObject")
	if len(scaledObjects) == 0 {
		t.Fatal("gpu-workers-keda.yaml missing KEDA ScaledObject")
	}
	var transcodeScaled bool
	for _, so := range scaledObjects {
		apiVersion, _ := lookup(so.Doc, "apiVersion")
		if !strings.HasPrefix(fmt.Sprint(apiVersion), "keda.sh/") {
			t.Fatalf("ScaledObject has unexpected apiVersion %v", apiVersion)
		}
		target, _ := lookup(so.Doc, "spec", "scaleTargetRef", "name")
		if target != "transcode-worker" {
			continue
		}
		transcodeScaled = true
		triggersAny, ok := lookup(so.Doc, "spec", "triggers")
		if !ok {
			t.Fatal("transcode-worker ScaledObject missing triggers")
		}
		triggers, ok := triggersAny.([]any)
		if !ok || len(triggers) == 0 {
			t.Fatal("transcode-worker ScaledObject triggers must be a non-empty list")
		}
		types := map[string]bool{}
		for _, tr := range triggers {
			typ, _ := lookup(tr, "type")
			if s, ok := typ.(string); ok {
				types[s] = true
			}
		}
		if !types["temporal"] {
			t.Fatalf("transcode-worker ScaledObject must include a temporal trigger, got %v", types)
		}
		if types["kafka"] {
			t.Fatalf("transcode-worker ScaledObject must not include legacy kafka trigger, got %v", types)
		}
	}
	if !transcodeScaled {
		t.Fatal("missing KEDA ScaledObject targeting transcode-worker")
	}
}

func depHasGPURequest(doc map[string]any, resource string, want int) bool {
	containersAny, ok := lookup(doc, "spec", "template", "spec", "containers")
	if !ok {
		return false
	}
	containers, ok := containersAny.([]any)
	if !ok {
		return false
	}
	for _, c := range containers {
		limitsAny, _ := lookup(c, "resources", "limits")
		limits, _ := limitsAny.(map[string]any)
		val, ok := limits[resource]
		if !ok {
			continue
		}
		if n, ok := toInt(val); ok && n == want {
			return true
		}
	}
	return false
}

func TestAPISIXRoutesExposure(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "apisix/routes.yaml"
	raw := artifacts.rawYAML[file]
	if strings.Contains(strings.ToLower(raw), "/v1/hooks") || strings.Contains(strings.ToLower(raw), "/v1/hook") {
		t.Fatal("APISIX routes must not expose internal /v1/hooks webhook endpoints")
	}
	docs := docsInFile(artifacts.yamlDocs, file)
	if len(docs) == 0 {
		t.Fatal("apisix/routes.yaml yielded no YAML document")
	}
	routesAny, ok := lookup(docs[0].Doc, "routes")
	if !ok {
		t.Fatal("apisix/routes.yaml missing top-level routes list")
	}
	routes, ok := routesAny.([]any)
	if !ok {
		t.Fatalf("apisix routes is not a list: %T", routesAny)
	}
	if len(routes) != 7 {
		t.Fatalf("expected exactly 7 public APISIX routes (3 API + 3 live media + 1 LiveKit WSS), got %d", len(routes))
	}
	expected := map[string]string{
		"/api/*": "bff-web.media-platform.svc.cluster.local:8080",
		"/drm/*": "drm-license.media-platform.svc.cluster.local:8081",
		"/qoe/*": "qoe-ingest.media-platform.svc.cluster.local:8082",
	}
	seen := map[string]bool{}
	seenMedia := map[string]bool{}
	seenLiveKitWSS := false
	expectedMedia := map[string]bool{
		"live-hls-playlist": true,
		"live-hls-segments": true,
		"live-flv-stream":   true,
	}
	for _, routeAny := range routes {
		route, ok := routeAny.(map[string]any)
		if !ok {
			t.Fatalf("APISIX route is not an object: %T", routeAny)
		}
		idAny, _ := lookup(route, "id")
		id, _ := idAny.(string)
		if id == "livekit-wss-signaling" {
			seenLiveKitWSS = true
			if uri, _ := lookup(route, "uri"); uri != "/rtc/*" {
				t.Fatalf("livekit-wss-signaling uri = %v, want /rtc/*", uri)
			}
			if ws, _ := lookup(route, "enable_websocket"); ws != true {
				t.Fatalf("livekit-wss-signaling must enable_websocket: true, got %v", ws)
			}
			nodesAny, ok := lookup(route, "upstream", "nodes")
			if !ok {
				t.Fatal("livekit-wss-signaling missing upstream nodes")
			}
			nodes, _ := nodesAny.(map[string]any)
			if _, ok := nodes["livekit-sfu.media-platform.svc.cluster.local:7880"]; !ok {
				t.Fatalf("livekit-wss-signaling upstream must target livekit-sfu:7880, got %v", nodes)
			}
			continue
		}
		if expectedMedia[id] {
			seenMedia[id] = true
			assertLiveMediaRoute(t, id, route)
			continue
		}
		uriAny, _ := lookup(routeAny, "uri")
		uri, _ := uriAny.(string)
		wantUpstream, ok := expected[uri]
		if !ok {
			t.Fatalf("unexpected public APISIX route uri %q", uri)
		}
		if seen[uri] {
			t.Fatalf("duplicate APISIX route uri %q", uri)
		}
		seen[uri] = true

		nodesAny, ok := lookup(routeAny, "upstream", "nodes")
		if !ok {
			t.Fatalf("route %s missing upstream nodes", uri)
		}
		nodes, ok := nodesAny.(map[string]any)
		if !ok {
			t.Fatalf("route %s upstream nodes is not a map", uri)
		}
		if _, ok := nodes[wantUpstream]; !ok {
			t.Fatalf("route %s must target upstream %s, got %v", uri, wantUpstream, nodes)
		}

		pluginsAny, ok := lookup(routeAny, "plugins")
		if !ok {
			t.Fatalf("route %s missing plugins", uri)
		}
		plugins, ok := pluginsAny.(map[string]any)
		if !ok {
			t.Fatalf("route %s plugins is not a map", uri)
		}
		for _, plugin := range []string{"cors", "jwt-auth", "limit-count"} {
			if _, ok := plugins[plugin]; !ok {
				t.Fatalf("route %s missing required plugin %q", uri, plugin)
			}
		}
	}
	for uri := range expected {
		if !seen[uri] {
			t.Fatalf("missing required APISIX route %s", uri)
		}
	}
	for id := range expectedMedia {
		if !seenMedia[id] {
			t.Fatalf("missing required APISIX media route %s", id)
		}
	}
	if !seenLiveKitWSS {
		t.Fatal("missing required APISIX route livekit-wss-signaling")
	}
}

func TestLiveKitPublicWSSAndTURNPolicies(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/media-edge.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)

	raw := artifacts.rawYAML[file]
	for _, token := range []string{"3478", "5349", "turn-udp", "turn-tls", "apisix-gateway", "livekit-egress"} {
		if !strings.Contains(raw, token) {
			t.Fatalf("media-edge.yaml missing required LiveKit WSS/TURN token %q", token)
		}
	}

	netpol, ok := findNamedDoc(docs, "NetworkPolicy", "livekit-internal-control")
	if !ok {
		t.Fatal("media-edge.yaml missing NetworkPolicy livekit-internal-control")
	}
	ingressAny, ok := lookup(netpol.Doc, "spec", "ingress")
	if !ok {
		t.Fatal("livekit-internal-control missing spec.ingress")
	}
	rendered := fmt.Sprint(ingressAny)
	for _, peer := range []string{"live-ctrl", "livekit-egress", "apisix-gateway", "7880"} {
		if !strings.Contains(rendered, peer) {
			t.Fatalf("livekit-internal-control must permit %q on 7880, got %s", peer, rendered)
		}
	}
}

func routeURIs(route map[string]any) []string {
	var uris []string
	if uriAny, ok := lookup(route, "uri"); ok {
		if uri, ok := uriAny.(string); ok && uri != "" {
			uris = append(uris, uri)
		}
	}
	if urisAny, ok := lookup(route, "uris"); ok {
		if list, ok := urisAny.([]any); ok {
			for _, item := range list {
				if uri, ok := item.(string); ok && uri != "" {
					uris = append(uris, uri)
				}
			}
		}
	}
	return uris
}

func assertLiveMediaRoute(t *testing.T, id string, route map[string]any) {
	t.Helper()
	if scheme, _ := lookup(route, "upstream", "scheme"); scheme != "http" {
		t.Fatalf("media route %s upstream scheme = %v, want http", id, scheme)
	}
	if nodesAny, ok := lookup(route, "upstream", "nodes"); !ok {
		t.Fatalf("media route %s missing upstream nodes", id)
	} else if nodes, ok := nodesAny.(map[string]any); !ok || len(nodes) == 0 {
		t.Fatalf("media route %s upstream nodes must be a non-empty map", id)
	}
	if proto, _ := lookup(route, "labels", "protocol"); !strings.Contains(fmt.Sprint(proto), "http2") || !strings.Contains(fmt.Sprint(proto), "http3") {
		t.Fatalf("media route %s must annotate HTTP/2 and HTTP/3 protocols, got %v", id, proto)
	}
	if http2, _ := lookup(route, "labels", "http2"); http2 != "true" {
		t.Fatalf("media route %s labels.http2 = %v, want true", id, http2)
	}
	if http3, _ := lookup(route, "labels", "http3"); http3 != "true" {
		t.Fatalf("media route %s labels.http3 = %v, want true", id, http3)
	}
	if altSvc, _ := lookup(route, "plugins", "response-rewrite", "headers", "set", "Alt-Svc"); altSvc != `h3=":443"; ma=86400` {
		t.Fatalf("media route %s Alt-Svc = %v, want h3=:443 ma=86400", id, altSvc)
	}

	switch id {
	case "live-hls-playlist":
		assertRouteHasURIs(t, id, route, []string{"/live/*.m3u8"})
		if got, _ := lookup(route, "plugins", "response-rewrite", "headers", "set", "Cache-Control"); got != "public, max-age=1, s-maxage=1, stale-while-revalidate=1" {
			t.Fatalf("playlist route Cache-Control = %v", got)
		}
		assertUnifiedProxyCache(t, id, route, 1)
	case "live-hls-segments":
		assertRouteHasURIs(t, id, route, []string{"/live/*.ts", "/live/*.m4s"})
		if got, _ := lookup(route, "plugins", "response-rewrite", "headers", "set", "Cache-Control"); got != "public, max-age=60, immutable" {
			t.Fatalf("segments route Cache-Control = %v", got)
		}
		assertUnifiedProxyCache(t, id, route, 60)
	case "live-flv-stream":
		assertRouteHasURIs(t, id, route, []string{"/live/*.flv"})
		if got, _ := lookup(route, "plugins", "response-rewrite", "headers", "set", "Cache-Control"); got != "no-store" {
			t.Fatalf("flv route Cache-Control = %v", got)
		}
	default:
		t.Fatalf("unexpected media route id %q", id)
	}
}

func assertRouteHasURIs(t *testing.T, id string, route map[string]any, want []string) {
	t.Helper()
	got := routeURIs(route)
	for _, target := range want {
		found := false
		for _, uri := range got {
			if uri == target {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("media route %s uris = %v, missing %q", id, got, target)
		}
	}
}

func assertUnifiedProxyCache(t *testing.T, id string, route map[string]any, ttl int) {
	t.Helper()
	cacheKeyAny, ok := lookup(route, "plugins", "proxy-cache", "cache_key")
	if !ok {
		t.Fatalf("media route %s missing proxy-cache.cache_key", id)
	}
	cacheKeyList, ok := cacheKeyAny.([]any)
	if !ok {
		t.Fatalf("media route %s proxy-cache.cache_key is not a list: %T", id, cacheKeyAny)
	}
	wantKey := []string{"$scheme", "$host", "$uri"}
	if len(cacheKeyList) != len(wantKey) {
		t.Fatalf("media route %s cache_key = %v, want %v", id, cacheKeyList, wantKey)
	}
	for i, want := range wantKey {
		if cacheKeyList[i] != want {
			t.Fatalf("media route %s cache_key[%d] = %v, want %q", id, i, cacheKeyList[i], want)
		}
	}
	if got, ok := toInt(mustLookup(t, route, "plugins", "proxy-cache", "cache_ttl")); !ok || got != ttl {
		t.Fatalf("media route %s proxy-cache.cache_ttl = %v, want %d", id, got, ttl)
	}
}

var (
	plaintextSecretLine = regexp.MustCompile(`(?im)^\s*["']?(password|passwd|secret|api[_-]?key|private[_-]?key|access[_-]?key|auth[_-]?key|sign[_-]?key|content[_-]?key|token)["']?\s*:\s*["']?[^\s"'{}#]+`)
	sensitiveYAMLKey    = regexp.MustCompile(`(?i)^(password|passwd|secret|api[_-]?key|private[_-]?key|access[_-]?key|auth[_-]?key|sign[_-]?key|content[_-]?key|token)$`)
	sensitiveEnvName    = regexp.MustCompile(`(?i)(PASSWORD|PASSWD|SECRET|TOKEN|CREDENTIAL|API_KEY|ACCESS_KEY|SIGNING_KEY|SIGN_KEY|(^|_)KEY($|_))`)
)

func TestNoPlaintextSecretsInYAML(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	secretKeyRefs := 0
	for rel, raw := range artifacts.rawYAML {
		lower := strings.ToLower(raw)
		if strings.Contains(lower, "authkey") || strings.Contains(lower, "auth_key") {
			t.Fatalf("%s contains forbidden plaintext CDN AuthKey marker", rel)
		}
		if loc := plaintextSecretLine.FindString(raw); loc != "" {
			t.Fatalf("%s contains suspected plaintext secret assignment: %q", rel, loc)
		}
	}

	for _, doc := range artifacts.yamlDocs {
		secretKeyRefs += inspectSensitiveEnv(t, doc.File, doc.Doc)
		inspectSensitiveYAMLKeys(t, doc.File, doc.Doc)
	}
	if secretKeyRefs < 15 {
		t.Fatalf("expected secrets to be injected via secretKeyRef, found only %d references", secretKeyRefs)
	}
}

func TestHelmDoesNotInjectMinioInsecureDevDefaults(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	for _, doc := range docsOfKind(artifacts.yamlDocs, "Deployment") {
		env, _, ok := deploymentContainerEnv(doc.Doc)
		if !ok {
			continue
		}
		if _, injected := env["MINIO_INSECURE_DEV_DEFAULTS"]; injected {
			name, _ := lookup(doc.Doc, "metadata", "name")
			t.Fatalf("Deployment %v must not inject MINIO_INSECURE_DEV_DEFAULTS", name)
		}
	}
	for rel, raw := range artifacts.rawYAML {
		if strings.Contains(raw, "MINIO_INSECURE_DEV_DEFAULTS") {
			t.Fatalf("%s must not reference MINIO_INSECURE_DEV_DEFAULTS", rel)
		}
	}
}

func inspectSensitiveEnv(t *testing.T, file string, v any) int {
	t.Helper()
	count := 0
	switch typed := v.(type) {
	case map[string]any:
		for k, val := range typed {
			if k == "env" {
				if envs, ok := val.([]any); ok {
					for _, envAny := range envs {
						env, ok := envAny.(map[string]any)
						if !ok {
							continue
						}
						name, _ := env["name"].(string)
						if !sensitiveEnvName.MatchString(name) {
							continue
						}
						if rawVal, hasValue := env["value"]; hasValue {
							if s, ok := rawVal.(string); !ok || strings.TrimSpace(s) != "" {
								t.Errorf("%s: sensitive env %s must not use plaintext value", file, name)
							}
						}
						refAny, ok := env["valueFrom"]
						ref, refOK := refAny.(map[string]any)
						secretRefAny, hasSecretRef := ref["secretKeyRef"]
						secretRef, secretOK := secretRefAny.(map[string]any)
						if !ok || !refOK || !hasSecretRef || !secretOK {
							t.Errorf("%s: sensitive env %s must reference valueFrom.secretKeyRef", file, name)
							continue
						}
						keyName, _ := secretRef["name"].(string)
						keyField, _ := secretRef["key"].(string)
						if strings.TrimSpace(keyName) == "" || strings.TrimSpace(keyField) == "" {
							t.Errorf("%s: sensitive env %s secretKeyRef requires non-empty name and key", file, name)
							continue
						}
						count++
					}
				}
			}
			count += inspectSensitiveEnv(t, file, val)
		}
	case []any:
		for _, val := range typed {
			count += inspectSensitiveEnv(t, file, val)
		}
	}
	return count
}

func inspectSensitiveYAMLKeys(t *testing.T, file string, v any) {
	t.Helper()
	switch typed := v.(type) {
	case map[string]any:
		for k, val := range typed {
			if sensitiveYAMLKey.MatchString(k) {
				if s, ok := val.(string); ok && strings.TrimSpace(s) != "" && !strings.HasPrefix(strings.TrimSpace(s), "{{") {
					t.Errorf("%s: key %q must not contain a plaintext scalar value", file, k)
				}
			}
			inspectSensitiveYAMLKeys(t, file, val)
		}
	case []any:
		for _, val := range typed {
			inspectSensitiveYAMLKeys(t, file, val)
		}
	}
}

func TestMonitoringAlertsAndDashboard(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "monitoring/alerts.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)
	ruleDoc, ok := findNamedDoc(docs, "PrometheusRule", "media-platform-qoe-alerts")
	if !ok {
		t.Fatal("monitoring/alerts.yaml missing PrometheusRule media-platform-qoe-alerts")
	}
	groupsAny, ok := lookup(ruleDoc.Doc, "spec", "groups")
	if !ok {
		t.Fatal("PrometheusRule missing spec.groups")
	}
	groups, ok := groupsAny.([]any)
	if !ok || len(groups) == 0 {
		t.Fatal("PrometheusRule groups must be a non-empty list")
	}
	alertNames := map[string]bool{}
	var expressions []string
	for _, groupAny := range groups {
		rulesAny, _ := lookup(groupAny, "rules")
		rules, _ := rulesAny.([]any)
		for _, ruleAny := range rules {
			alert, _ := lookup(ruleAny, "alert")
			if s, ok := alert.(string); ok {
				alertNames[s] = true
			}
			expr, _ := lookup(ruleAny, "expr")
			if s, ok := expr.(string); ok {
				expressions = append(expressions, s)
			}
		}
	}
	for _, want := range []string{
		"CDNStallRateHigh",
		"QoEErrorRateHigh",
		"KratosBBRRejectRateHigh",
		"TranscodeGPUQueueBacklogHigh",
	} {
		if !alertNames[want] {
			t.Fatalf("monitoring/alerts.yaml missing alert %s", want)
		}
	}
	joined := strings.Join(expressions, "\n")
	for _, token := range []string{"> 0.05", "> 0.02", "[3m]", "kratos_bbr", "queue_backlog"} {
		if !strings.Contains(joined, token) {
			t.Fatalf("Prometheus alert expressions missing required token %q", token)
		}
	}

	dashboard, ok := artifacts.jsonDocs["monitoring/grafana-qoe-dashboard.json"]
	if !ok {
		t.Fatal("monitoring/grafana-qoe-dashboard.json missing")
	}
	panelsAny, ok := lookup(dashboard, "panels")
	if !ok {
		t.Fatal("Grafana dashboard missing panels")
	}
	panels, ok := panelsAny.([]any)
	if !ok || len(panels) == 0 {
		t.Fatal("Grafana dashboard panels must be a non-empty list")
	}
	for i, panelAny := range panels {
		panel, ok := panelAny.(map[string]any)
		if !ok {
			t.Fatalf("panel %d is not an object", i)
		}
		if title, _ := panel["title"].(string); title == "" {
			t.Fatalf("panel %d missing title", i)
		}
		targetsAny, ok := panel["targets"]
		if !ok {
			t.Fatalf("panel %d missing targets", i)
		}
		targets, ok := targetsAny.([]any)
		if !ok || len(targets) == 0 {
			t.Fatalf("panel %d targets must be a non-empty list", i)
		}
		for j, targetAny := range targets {
			target, ok := targetAny.(map[string]any)
			if !ok {
				t.Fatalf("panel %d target %d is not an object", i, j)
			}
			if expr, _ := target["expr"].(string); strings.TrimSpace(expr) == "" {
				t.Fatalf("panel %d target %d missing expr", i, j)
			}
		}
	}
}

func TestTieredTranscodeWorkerPoolsAndKEDA(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const file = "k8s/media-platform/templates/gpu-workers-keda.yaml"
	docs := docsInFile(artifacts.yamlDocs, file)

	type wantPool struct {
		name         string
		pool         string
		taskQueue    string
		useNVENC     string
		scratchSize  string
		gpu          bool
		minReplicas  int
		maxReplicas  int
		serviceName  string
		scaledObject string
	}
	cases := []wantPool{
		{
			name:         "worker-fast-cpu",
			pool:         "cpu-general",
			taskQueue:    temporalcfg.VodTranscodeCPUTaskQueue,
			useNVENC:     "false",
			scratchSize:  "30Gi",
			gpu:          false,
			minReplicas:  1,
			maxReplicas:  16,
			serviceName:  "worker-fast-cpu-metrics",
			scaledObject: "worker-fast-cpu-scaledobject",
		},
		{
			name:         "worker-hq-gpu",
			pool:         "gpu-nvenc",
			taskQueue:    temporalcfg.VodTranscodeHQTaskQueue,
			useNVENC:     "true",
			scratchSize:  "50Gi",
			gpu:          true,
			minReplicas:  1,
			maxReplicas:  20,
			serviceName:  "worker-hq-gpu-metrics",
			scaledObject: "worker-hq-gpu-scaledobject",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dep, ok := findNamedDoc(docs, "Deployment", tc.name)
			if !ok {
				t.Fatalf("gpu-workers-keda.yaml missing Deployment %s", tc.name)
			}
			graceAny, ok := lookup(dep.Doc, "spec", "template", "spec", "terminationGracePeriodSeconds")
			if !ok {
				t.Fatalf("Deployment %s missing terminationGracePeriodSeconds", tc.name)
			}
			if grace, ok := toInt(graceAny); !ok || grace != 300 {
				t.Fatalf("Deployment %s terminationGracePeriodSeconds = %v, want 300", tc.name, graceAny)
			}
			selectorAny, ok := lookup(dep.Doc, "spec", "template", "spec", "nodeSelector")
			if !ok {
				t.Fatalf("Deployment %s missing nodeSelector", tc.name)
			}
			selector, _ := selectorAny.(map[string]any)
			if selector["media.example.com/node-pool"] != tc.pool {
				t.Fatalf("Deployment %s nodeSelector pool = %v, want %s", tc.name, selector["media.example.com/node-pool"], tc.pool)
			}
			if !hasNodeAffinityPool(dep.Doc, tc.pool) {
				t.Fatalf("Deployment %s missing nodeAffinity for pool %s", tc.name, tc.pool)
			}
			if tc.gpu {
				if !depHasGPURequest(dep.Doc, "nvidia.com/gpu", 1) {
					t.Fatalf("Deployment %s must request nvidia.com/gpu: 1", tc.name)
				}
				for _, model := range []string{"nvidia-l4", "nvidia-t4"} {
					if !strings.Contains(fmt.Sprint(dep.Doc), model) {
						t.Fatalf("Deployment %s missing GPU model affinity %q", tc.name, model)
					}
				}
				if !deploymentHasGPUToleration(dep.Doc) {
					t.Fatalf("Deployment %s missing nvidia.com/gpu toleration", tc.name)
				}
			} else if depHasGPURequest(dep.Doc, "nvidia.com/gpu", 1) {
				t.Fatalf("CPU Deployment %s must not request GPUs", tc.name)
			}

			env, container, ok := deploymentContainerEnv(dep.Doc)
			if !ok {
				t.Fatalf("Deployment %s missing container/env", tc.name)
			}
			wantEnv := map[string]string{
				"VOD_USE_NVENC":               tc.useNVENC,
				"TEMPORAL_TASK_QUEUE":         tc.taskQueue,
				"TEMPORAL_NAMESPACE":          expectedTemporalNamespace,
				"VOD_WORK_DIR":                "/scratch",
				"VOD_MIN_FREE_BYTES":          "4294967296",
				"VOD_MAX_SCRATCH_USAGE_RATIO": "0.85",
				"VOD_SCRATCH_TTL":             "2h",
			}
			for name, want := range wantEnv {
				item, ok := env[name]
				if !ok {
					t.Fatalf("Deployment %s missing env %s", tc.name, name)
				}
				if got, ok := item["value"].(string); !ok || got != want {
					t.Fatalf("Deployment %s env %s = %v, want %q", tc.name, name, item["value"], want)
				}
			}
			for _, secretEnv := range []string{
				"MINIO_ACCESS_KEY", "MINIO_SECRET_KEY",
				"OSS_ACCESS_KEY_ID", "OSS_SECRET_ACCESS_KEY",
				"DRM_KMS_API_KEY", "MODERATION_API_KEY",
			} {
				item, ok := env[secretEnv]
				if !ok {
					t.Fatalf("Deployment %s missing sensitive env %s", tc.name, secretEnv)
				}
				if !envUsesSecretKeyRef(item) {
					t.Fatalf("Deployment %s env %s must use valueFrom.secretKeyRef", tc.name, secretEnv)
				}
			}
			for name, item := range env {
				if !sensitiveEnvName.MatchString(name) {
					continue
				}
				if !envUsesSecretKeyRef(item) {
					t.Fatalf("Deployment %s sensitive env %s must use valueFrom.secretKeyRef", tc.name, name)
				}
				if rawVal, hasValue := item["value"]; hasValue {
					if s, ok := rawVal.(string); !ok || strings.TrimSpace(s) != "" {
						t.Fatalf("Deployment %s sensitive env %s must not use plaintext value", tc.name, name)
					}
				}
			}

			if got, ok := deploymentScratchVolumeSize(container, dep.Doc, "/scratch"); !ok || got != tc.scratchSize {
				t.Fatalf("Deployment %s /scratch emptyDir sizeLimit = %v (ok=%v), want %s", tc.name, got, ok, tc.scratchSize)
			}

			svc, ok := findNamedDoc(docs, "Service", tc.serviceName)
			if !ok {
				t.Fatalf("gpu-workers-keda.yaml missing Service %s", tc.serviceName)
			}
			if selectorAny, _ := lookup(svc.Doc, "spec", "selector"); selectorAny == nil {
				t.Fatalf("Service %s missing selector", tc.serviceName)
			}

			so, ok := findNamedDoc(docs, "ScaledObject", tc.scaledObject)
			if !ok {
				t.Fatalf("gpu-workers-keda.yaml missing ScaledObject %s", tc.scaledObject)
			}
			apiVersion, _ := lookup(so.Doc, "apiVersion")
			if !strings.HasPrefix(fmt.Sprint(apiVersion), "keda.sh/") {
				t.Fatalf("ScaledObject %s has unexpected apiVersion %v", tc.scaledObject, apiVersion)
			}
			if target, _ := lookup(so.Doc, "spec", "scaleTargetRef", "name"); target != tc.name {
				t.Fatalf("ScaledObject %s targets %v, want %s", tc.scaledObject, target, tc.name)
			}
			if got, _ := toInt(mustLookup(t, so.Doc, "spec", "minReplicaCount")); got != tc.minReplicas {
				t.Fatalf("ScaledObject %s minReplicaCount = %v, want %d", tc.scaledObject, got, tc.minReplicas)
			}
			if got, _ := toInt(mustLookup(t, so.Doc, "spec", "maxReplicaCount")); got != tc.maxReplicas {
				t.Fatalf("ScaledObject %s maxReplicaCount = %v, want %d", tc.scaledObject, got, tc.maxReplicas)
			}
			if !scaledObjectHasTemporalTrigger(so.Doc, tc.taskQueue) {
				t.Fatalf("ScaledObject %s missing temporal trigger for taskQueue %s", tc.scaledObject, tc.taskQueue)
			}
		})
	}

	// Existing GPU worker resources must remain intact alongside the new pools.
	for _, name := range []string{"transcode-worker", "livekit-egress"} {
		if _, ok := findNamedDoc(docs, "Deployment", name); !ok {
			t.Fatalf("existing Deployment %s must be preserved", name)
		}
	}
	for _, name := range []string{"transcode-worker-metrics", "livekit-egress-metrics"} {
		if _, ok := findNamedDoc(docs, "Service", name); !ok {
			t.Fatalf("existing Service %s must be preserved", name)
		}
	}
	for _, name := range []string{"transcode-worker-scaledobject", "livekit-egress-scaledobject"} {
		if _, ok := findNamedDoc(docs, "ScaledObject", name); !ok {
			t.Fatalf("existing ScaledObject %s must be preserved", name)
		}
	}
}

func TestKEDAQueueNamespaceSemanticsAlignedWithCode(t *testing.T) {
	artifacts := loadDeployArtifacts(t)
	const chartFile = "k8s/media-platform/templates/gpu-workers-keda.yaml"
	docs := docsInFile(artifacts.yamlDocs, chartFile)

	validQueues := make(map[string]bool)
	for _, queue := range temporalcfg.ValidVodTaskQueues() {
		validQueues[queue] = true
	}
	for _, required := range []string{
		temporalcfg.VodTranscodeTaskQueue,
		temporalcfg.VodTranscodeHQTaskQueue,
		temporalcfg.VodTranscodeCPUTaskQueue,
		temporalcfg.VodTranscodeGPUTaskQueue,
	} {
		if !validQueues[required] {
			t.Fatalf("temporalcfg.ValidVodTaskQueues() missing %q", required)
		}
	}

	deploymentEnvs := make(map[string]map[string]map[string]any)
	for _, dep := range docsOfKind(docs, "Deployment") {
		name, _ := lookup(dep.Doc, "metadata", "name")
		nameStr, _ := name.(string)
		env, _, ok := deploymentContainerEnv(dep.Doc)
		if !ok || nameStr == "" {
			continue
		}
		if _, hasTemporalQueue := env["TEMPORAL_TASK_QUEUE"]; hasTemporalQueue {
			deploymentEnvs[nameStr] = env
		}
	}

	for name, env := range deploymentEnvs {
		queue := envValue(env, "TEMPORAL_TASK_QUEUE")
		if !validQueues[queue] {
			t.Errorf("Deployment %s TEMPORAL_TASK_QUEUE = %q, not in temporalcfg.ValidVodTaskQueues()", name, queue)
		}
		namespace := envValue(env, "TEMPORAL_NAMESPACE")
		if namespace == "" {
			t.Errorf("Deployment %s missing TEMPORAL_NAMESPACE", name)
		} else if namespace != expectedTemporalNamespace {
			t.Errorf("Deployment %s TEMPORAL_NAMESPACE = %q, want %q", name, namespace, expectedTemporalNamespace)
		}
	}

	wantDeploymentQueues := map[string]string{
		"transcode-worker": temporalcfg.VodTranscodeGPUTaskQueue,
		"worker-fast-cpu":  temporalcfg.VodTranscodeCPUTaskQueue,
		"worker-hq-gpu":    temporalcfg.VodTranscodeHQTaskQueue,
	}
	for name, want := range wantDeploymentQueues {
		env, ok := deploymentEnvs[name]
		if !ok {
			t.Fatalf("Deployment %s missing Temporal env", name)
		}
		if got := envValue(env, "TEMPORAL_TASK_QUEUE"); got != want {
			t.Errorf("Deployment %s TEMPORAL_TASK_QUEUE = %q, want %q", name, got, want)
		}
	}

	sawTemporalTriggerFor := make(map[string]bool)
	for _, so := range docsOfKind(docs, "ScaledObject") {
		soName, _ := lookup(so.Doc, "metadata", "name")
		target, _ := lookup(so.Doc, "spec", "scaleTargetRef", "name")
		targetName, _ := target.(string)
		triggersAny, ok := lookup(so.Doc, "spec", "triggers")
		if !ok {
			t.Errorf("ScaledObject %v missing spec.triggers", soName)
			continue
		}
		triggers, ok := triggersAny.([]any)
		if !ok {
			t.Errorf("ScaledObject %v spec.triggers is not a list", soName)
			continue
		}
		for _, triggerAny := range triggers {
			trigger, ok := triggerAny.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := lookup(trigger, "type")
			metadataAny, _ := lookup(trigger, "metadata")
			metadata, _ := metadataAny.(map[string]any)
			switch typ {
			case "temporal":
				queue, _ := metadata["taskQueue"].(string)
				if !validQueues[queue] {
					t.Errorf("ScaledObject %v temporal taskQueue = %q, not in temporalcfg.ValidVodTaskQueues()", soName, queue)
				}
				namespace, _ := metadata["namespace"].(string)
				if namespace == "" {
					t.Errorf("ScaledObject %v temporal trigger missing metadata.namespace", soName)
				} else if namespace != expectedTemporalNamespace {
					t.Errorf("ScaledObject %v temporal metadata.namespace = %q, want %q", soName, namespace, expectedTemporalNamespace)
				}
				if env, ok := deploymentEnvs[targetName]; ok {
					if got := envValue(env, "TEMPORAL_TASK_QUEUE"); got != queue {
						t.Errorf("ScaledObject %v taskQueue %q does not match Deployment %s TEMPORAL_TASK_QUEUE %q", soName, queue, targetName, got)
					}
					if got := envValue(env, "TEMPORAL_NAMESPACE"); got != namespace {
						t.Errorf("ScaledObject %v metadata.namespace %q does not match Deployment %s TEMPORAL_NAMESPACE %q", soName, namespace, targetName, got)
					}
				}
				sawTemporalTriggerFor[targetName] = true
			case "kafka":
				topic, _ := metadata["topic"].(string)
				if strings.TrimSpace(topic) == "vod.transcode.tasks" {
					t.Errorf("ScaledObject %v still has Kafka trigger for non-existent topic %q", soName, topic)
				}
				if targetName == "transcode-worker" {
					t.Errorf("ScaledObject %v must not configure a Kafka trigger for transcode-worker", soName)
				}
			}
		}
	}
	for name := range wantDeploymentQueues {
		if !sawTemporalTriggerFor[name] {
			t.Errorf("Deployment %s missing temporal KEDA ScaledObject trigger", name)
		}
	}

	for _, rel := range []string{chartFile, "k8s/media-platform/values.yaml"} {
		if strings.Contains(artifacts.rawYAML[rel], "vod.transcode.tasks") {
			t.Errorf("%s must not reference removed transcoding Kafka topic vod.transcode.tasks", rel)
		}
	}

	valuesDocs := docsInFile(artifacts.yamlDocs, "k8s/media-platform/values.yaml")
	if len(valuesDocs) == 0 {
		t.Fatal("values.yaml did not yield a document")
	}
	values := valuesDocs[0].Doc
	assertValueString := func(want string, keys ...string) {
		t.Helper()
		got, ok := lookup(values, keys...)
		if !ok {
			t.Fatalf("values.yaml missing %s", strings.Join(keys, "."))
		}
		if got != want {
			t.Errorf("values.yaml %s = %v, want %q", strings.Join(keys, "."), got, want)
		}
	}
	assertValueString(temporalcfg.VodTranscodeGPUTaskQueue, "keda", "transcodeWorker", "temporal", "taskQueue")
	assertValueString(expectedTemporalNamespace, "keda", "transcodeWorker", "temporal", "namespace")
	assertValueString(temporalcfg.VodTranscodeCPUTaskQueue, "keda", "workerFastCpu", "temporal", "taskQueue")
	assertValueString(expectedTemporalNamespace, "keda", "workerFastCpu", "temporal", "namespace")
	assertValueString(temporalcfg.VodTranscodeHQTaskQueue, "keda", "workerHqGpu", "temporal", "taskQueue")
	assertValueString(expectedTemporalNamespace, "keda", "workerHqGpu", "temporal", "namespace")
	assertValueString(temporalcfg.VodTranscodeCPUTaskQueue, "transcodeWorkers", "fastCpu", "taskQueue")
	assertValueString(temporalcfg.VodTranscodeHQTaskQueue, "transcodeWorkers", "hqGpu", "taskQueue")
	if _, ok := lookup(values, "keda", "transcodeWorker", "kafka"); ok {
		t.Error("values.yaml keda.transcodeWorker must not configure a kafka trigger")
	}
}

func mustLookup(t *testing.T, v any, keys ...string) any {
	t.Helper()
	got, ok := lookup(v, keys...)
	if !ok {
		t.Fatalf("missing key path %v", keys)
	}
	return got
}

func deploymentContainerEnv(doc map[string]any) (map[string]map[string]any, map[string]any, bool) {
	containersAny, ok := lookup(doc, "spec", "template", "spec", "containers")
	if !ok {
		return nil, nil, false
	}
	containers, ok := containersAny.([]any)
	if !ok || len(containers) == 0 {
		return nil, nil, false
	}
	container, ok := containers[0].(map[string]any)
	if !ok {
		return nil, nil, false
	}
	envAny, ok := lookup(container, "env")
	if !ok {
		return nil, nil, false
	}
	envList, ok := envAny.([]any)
	if !ok {
		return nil, nil, false
	}
	env := make(map[string]map[string]any, len(envList))
	for _, itemAny := range envList {
		item, ok := itemAny.(map[string]any)
		if !ok {
			continue
		}
		name, _ := item["name"].(string)
		if name != "" {
			env[name] = item
		}
	}
	return env, container, true
}

func envValue(env map[string]map[string]any, name string) string {
	item, ok := env[name]
	if !ok {
		return ""
	}
	val, _ := item["value"].(string)
	return val
}

func envUsesSecretKeyRef(item map[string]any) bool {
	refAny, ok := item["valueFrom"]
	if !ok {
		return false
	}
	ref, ok := refAny.(map[string]any)
	if !ok {
		return false
	}
	secretRefAny, ok := ref["secretKeyRef"]
	if !ok {
		return false
	}
	secretRef, ok := secretRefAny.(map[string]any)
	if !ok {
		return false
	}
	name, _ := secretRef["name"].(string)
	key, _ := secretRef["key"].(string)
	return strings.TrimSpace(name) != "" && strings.TrimSpace(key) != ""
}

func deploymentScratchVolumeSize(container, doc map[string]any, mountPath string) (string, bool) {
	mountsAny, ok := lookup(container, "volumeMounts")
	if !ok {
		return "", false
	}
	mounts, ok := mountsAny.([]any)
	if !ok {
		return "", false
	}
	volumeName := ""
	for _, mountAny := range mounts {
		mount, ok := mountAny.(map[string]any)
		if !ok {
			continue
		}
		if path, _ := mount["mountPath"].(string); path == mountPath {
			volumeName, _ = mount["name"].(string)
			break
		}
	}
	if volumeName == "" {
		return "", false
	}
	volumesAny, ok := lookup(doc, "spec", "template", "spec", "volumes")
	if !ok {
		return "", false
	}
	volumes, ok := volumesAny.([]any)
	if !ok {
		return "", false
	}
	for _, volumeAny := range volumes {
		volume, ok := volumeAny.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := volume["name"].(string); name != volumeName {
			continue
		}
		emptyDirAny, ok := volume["emptyDir"]
		if !ok {
			return "", false
		}
		emptyDir, ok := emptyDirAny.(map[string]any)
		if !ok {
			return "", false
		}
		size, ok := emptyDir["sizeLimit"]
		if !ok {
			return "", false
		}
		return fmt.Sprint(size), true
	}
	return "", false
}

func deploymentHasGPUToleration(doc map[string]any) bool {
	tolerationsAny, ok := lookup(doc, "spec", "template", "spec", "tolerations")
	if !ok {
		return false
	}
	tolerations, ok := tolerationsAny.([]any)
	if !ok {
		return false
	}
	for _, tolerationAny := range tolerations {
		toleration, ok := tolerationAny.(map[string]any)
		if !ok {
			continue
		}
		key, _ := toleration["key"].(string)
		effect, _ := toleration["effect"].(string)
		if key == "nvidia.com/gpu" && effect == "NoSchedule" {
			return true
		}
	}
	return false
}

func scaledObjectHasTemporalTrigger(doc map[string]any, taskQueue string) bool {
	triggersAny, ok := lookup(doc, "spec", "triggers")
	if !ok {
		return false
	}
	triggers, ok := triggersAny.([]any)
	if !ok {
		return false
	}
	for _, triggerAny := range triggers {
		trigger, ok := triggerAny.(map[string]any)
		if !ok {
			continue
		}
		if typ, _ := trigger["type"].(string); typ != "temporal" {
			continue
		}
		if metadataAny, ok := trigger["metadata"]; ok {
			metadata, ok := metadataAny.(map[string]any)
			if !ok {
				continue
			}
			if queue, _ := metadata["taskQueue"].(string); queue == taskQueue {
				return true
			}
		}
	}
	return false
}
