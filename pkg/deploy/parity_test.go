package deploy

import (
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func deploymentContainerPorts(doc map[string]any) (byName map[string]int, byNum map[int]string, ok bool) {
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
	portsAny, ok := lookup(container, "ports")
	if !ok {
		return nil, nil, false
	}
	portsList, ok := portsAny.([]any)
	if !ok {
		return nil, nil, false
	}
	byName = make(map[string]int, len(portsList))
	byNum = make(map[int]string, len(portsList))
	for _, pAny := range portsList {
		p, ok := pAny.(map[string]any)
		if !ok {
			continue
		}
		num, numOK := toInt(p["containerPort"])
		if !numOK {
			continue
		}
		name, _ := p["name"].(string)
		if name != "" {
			byName[name] = num
		}
		byNum[num] = name
	}
	return byName, byNum, true
}

func servicePorts(doc map[string]any) map[int]any {
	out := make(map[int]any)
	portsAny, ok := lookup(doc, "spec", "ports")
	if !ok {
		return out
	}
	portsList, ok := portsAny.([]any)
	if !ok {
		return out
	}
	for _, pAny := range portsList {
		p, ok := pAny.(map[string]any)
		if !ok {
			continue
		}
		if portNum, ok := toInt(p["port"]); ok {
			out[portNum] = p["targetPort"]
		}
	}
	return out
}

func parsePortSuffix(addr string) (int, bool) {
	addr = strings.TrimSpace(addr)
	if !strings.HasPrefix(addr, ":") {
		_, portStr, err := net.SplitHostPort(addr)
		if err != nil {
			return 0, false
		}
		n, err := strconv.Atoi(portStr)
		return n, err == nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(addr, ":"))
	return n, err == nil
}

func parseHostPortTarget(raw string) (serviceName string, port int, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, false
	}
	hostPort := raw
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			return "", 0, false
		}
		hostPort = u.Host
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		return "", 0, false
	}
	p, err := strconv.Atoi(portStr)
	if err != nil {
		return "", 0, false
	}
	// Strip cluster DNS suffix (<svc>.media-platform.svc.cluster.local -> <svc>).
	if idx := strings.IndexByte(host, '.'); idx > 0 {
		host = host[:idx]
	}
	return host, p, true
}

func TestK8sEnvVarSemanticParity(t *testing.T) {
	artifacts := loadDeployArtifacts(t)

	// Disallow known dead/typo env names across all Go service Deployments.
	forbiddenDeadEnvs := []string{
		"TEMPORAL_ADDRESS",
		"DB_PASSWORD",
		"REDIS_PASSWORD",
		"REDIS_ACCOUNT_PASSWORD",
		"REDIS_CACHE_PASSWORD",
		"CENTRIFUGO_GRPC_API_KEY",
		"KAFKA_SASL_CREDENTIAL",
	}

	// Exact contract of Go-consumed env vars for each Deployment managed by this repo.
	allowedEnvs := map[string]map[string]bool{
		"bff-web": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"BFF_HTTP_ADDR": true, "VOD_GRPC_ADDR": true, "LIVE_GRPC_ADDR": true,
			"GSLB_GRPC_ADDR": true, "DRM_GRPC_ADDR": true, "INTERACT_GRPC_ADDR": true,
			"QOE_GRPC_ADDR": true, "SRS_API_URL": true, "LIVE_HLS_PUBLIC_PREFIX": true,
			"JWT_SECRET": true,
		},
		"media-vod": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"VOD_GRPC_ADDR": true, "DATABASE_URL": true, "TEMPORAL_ADDR": true,
			"TEMPORAL_NAMESPACE": true, "TEMPORAL_TASK_QUEUE": true,
			"MINIO_ENDPOINT": true, "MINIO_ACCESS_KEY": true, "MINIO_SECRET_KEY": true,
			"CLICKHOUSE_HTTP_URL": true, "CLICKHOUSE_USER": true, "CLICKHOUSE_PASSWORD": true,
		},
		"live-ctrl": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"LIVE_GRPC_ADDR": true, "LIVE_WEBHOOK_ADDR": true,
			"DATABASE_URL": true, "REDIS_ADDR": true, "VOD_GRPC_ADDR": true,
			"LIVEKIT_URL": true, "LIVEKIT_API_KEY": true, "LIVEKIT_API_SECRET": true,
			"SRS_API_URL": true, "SRS_HTTP_URL": true, "SRS_RTMP_URL": true, "SRS_HOOK_SECRET": true,
			"CENTRIFUGO_API_URL": true, "CENTRIFUGO_API_KEY": true,
		},
		"gslb-cdn": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"GSLB_GRPC_ADDR": true, "REDIS_ADDR": true, "GSLB_INTERNAL_AUTH_TOKEN": true,
		},
		"drm-license": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"DRM_HTTP_ADDR": true, "DRM_GRPC_ADDR": true, "REDIS_ADDR": true,
			"DRM_KMS_MODE": true, "DRM_KMS_PROXY_URL": true, "DRM_KMS_API_KEY": true,
			"DRM_WIDEVINE_LICENSE_URL": true, "DRM_FAIRPLAY_LICENSE_URL": true,
			"DRM_KMS_KEYS_URL": true, "DRM_KMS_TENANT_ID": true, "DRM_KMS_MTLS_CERT_FILE": true,
			"DRM_KMS_MTLS_KEY_FILE": true, "DRM_KMS_CA_FILE": true,
		},
		"interact": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"INTERACT_GRPC_ADDR": true, "DATABASE_URL": true, "REDIS_ADDR": true,
			"KAFKA_BROKERS": true, "KAFKA_CONSUMER_GROUP": true,
			"CENTRIFUGO_API_URL": true, "CENTRIFUGO_API_KEY": true,
			"CENTRIFUGO_WS_URL": true, "CENTRIFUGO_TOKEN_HMAC_SECRET": true,
		},
		"qoe-ingest": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"QOE_HTTP_ADDR": true, "QOE_GRPC_ADDR": true, "REDIS_ADDR": true,
			"GSLB_GRPC_ADDR": true, "GSLB_INTERNAL_AUTH_TOKEN": true,
			"QOE_AUTO_DEGRADE_ENABLED": true, "KAFKA_BROKERS": true,
			"CLICKHOUSE_HTTP_URL": true, "CLICKHOUSE_USER": true, "CLICKHOUSE_PASSWORD": true,
		},
		"transcode-worker": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"VOD_USE_NVENC": true, "USE_NVENC": true, "TEMPORAL_ADDR": true,
			"TEMPORAL_NAMESPACE": true, "TEMPORAL_TASK_QUEUE": true,
			"VOD_WORK_DIR": true, "VOD_MIN_FREE_BYTES": true,
			"VOD_MAX_SCRATCH_USAGE_RATIO": true, "VOD_SCRATCH_TTL": true,
			"MINIO_ENDPOINT": true, "MINIO_ACCESS_KEY": true, "MINIO_SECRET_KEY": true,
			"VOD_GRPC_ADDR": true,
		},
		"worker-fast-cpu": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"VOD_USE_NVENC": true, "USE_NVENC": true, "TEMPORAL_ADDR": true,
			"TEMPORAL_NAMESPACE": true, "TEMPORAL_TASK_QUEUE": true,
			"VOD_WORK_DIR": true, "VOD_MIN_FREE_BYTES": true,
			"VOD_MAX_SCRATCH_USAGE_RATIO": true, "VOD_SCRATCH_TTL": true,
			"MINIO_ENDPOINT": true, "MINIO_ACCESS_KEY": true, "MINIO_SECRET_KEY": true,
			"VOD_GRPC_ADDR": true,
			// Preserved compatibility secrets asserted by TestTieredTranscodeWorkerPoolsAndKEDA.
			"OSS_ACCESS_KEY_ID": true, "OSS_SECRET_ACCESS_KEY": true,
			"DRM_KMS_API_KEY": true, "MODERATION_API_KEY": true,
		},
		"worker-hq-gpu": {
			"APP_ENV": true, "METRICS_ADDR": true, "OTEL_SERVICE_NAME": true,
			"VOD_USE_NVENC": true, "USE_NVENC": true, "TEMPORAL_ADDR": true,
			"TEMPORAL_NAMESPACE": true, "TEMPORAL_TASK_QUEUE": true,
			"VOD_WORK_DIR": true, "VOD_MIN_FREE_BYTES": true,
			"VOD_MAX_SCRATCH_USAGE_RATIO": true, "VOD_SCRATCH_TTL": true,
			"MINIO_ENDPOINT": true, "MINIO_ACCESS_KEY": true, "MINIO_SECRET_KEY": true,
			"VOD_GRPC_ADDR": true,
			// Preserved compatibility secrets asserted by TestTieredTranscodeWorkerPoolsAndKEDA.
			"OSS_ACCESS_KEY_ID": true, "OSS_SECRET_ACCESS_KEY": true,
			"DRM_KMS_API_KEY": true, "MODERATION_API_KEY": true,
		},
	}

	// Required bind env -> containerPort name mapping for every Go server Deployment.
	bindEnvs := map[string]map[string]string{
		"bff-web":          {"BFF_HTTP_ADDR": "http", "METRICS_ADDR": "metrics"},
		"media-vod":        {"VOD_GRPC_ADDR": "grpc", "METRICS_ADDR": "metrics"},
		"live-ctrl":        {"LIVE_GRPC_ADDR": "grpc", "LIVE_WEBHOOK_ADDR": "webhook-internal", "METRICS_ADDR": "metrics"},
		"gslb-cdn":         {"GSLB_GRPC_ADDR": "grpc", "METRICS_ADDR": "metrics"},
		"drm-license":      {"DRM_HTTP_ADDR": "http", "DRM_GRPC_ADDR": "grpc", "METRICS_ADDR": "metrics"},
		"interact":         {"INTERACT_GRPC_ADDR": "grpc", "METRICS_ADDR": "metrics"},
		"qoe-ingest":       {"QOE_HTTP_ADDR": "http", "QOE_GRPC_ADDR": "grpc", "METRICS_ADDR": "metrics"},
		"transcode-worker": {"METRICS_ADDR": "metrics"},
		"worker-fast-cpu":  {"METRICS_ADDR": "metrics"},
		"worker-hq-gpu":    {"METRICS_ADDR": "metrics"},
	}

	for svcName, allowed := range allowedEnvs {
		dep, ok := findNamedDoc(artifacts.yamlDocs, "Deployment", svcName)
		if !ok {
			t.Fatalf("missing Deployment %s", svcName)
		}
		env, _, ok := deploymentContainerEnv(dep.Doc)
		if !ok {
			t.Fatalf("Deployment %s missing container env", svcName)
		}
		if got := envValue(env, "APP_ENV"); got != "production" {
			t.Errorf("Deployment %s APP_ENV = %q, want production", svcName, got)
		}
		for _, dead := range forbiddenDeadEnvs {
			if _, present := env[dead]; present {
				t.Errorf("Deployment %s must not declare dead/mismatched env %s", svcName, dead)
			}
		}
		for envName := range env {
			if !allowed[envName] {
				t.Errorf("Deployment %s declares unconsumed env %s (update Go service or remove drift)", svcName, envName)
			}
		}

		portsByName, _, ok := deploymentContainerPorts(dep.Doc)
		if !ok {
			t.Fatalf("Deployment %s missing container ports", svcName)
		}
		for envKey, portName := range bindEnvs[svcName] {
			bindVal := envValue(env, envKey)
			bindPort, parsed := parsePortSuffix(bindVal)
			if !parsed {
				t.Errorf("Deployment %s missing/invalid bind env %s=%q", svcName, envKey, bindVal)
				continue
			}
			wantPort, exists := portsByName[portName]
			if !exists {
				t.Errorf("Deployment %s missing containerPort named %q for %s", svcName, portName, envKey)
				continue
			}
			if bindPort != wantPort {
				t.Errorf("Deployment %s %s binds :%d, but containerPort %q is %d", svcName, envKey, bindPort, portName, wantPort)
			}
		}
	}
}

func TestK8sServicePortAndCrossServiceWiringParity(t *testing.T) {
	artifacts := loadDeployArtifacts(t)

	deployPortsByName := make(map[string]map[string]int)
	deployPortsByNum := make(map[string]map[int]string)
	for _, dep := range docsOfKind(artifacts.yamlDocs, "Deployment") {
		nameAny, _ := lookup(dep.Doc, "metadata", "name")
		name, _ := nameAny.(string)
		byName, byNum, ok := deploymentContainerPorts(dep.Doc)
		if ok && name != "" {
			deployPortsByName[name] = byName
			deployPortsByNum[name] = byNum
		}
	}

	svcPortIndex := make(map[string]map[int]any)
	for _, svc := range docsOfKind(artifacts.yamlDocs, "Service") {
		nameAny, _ := lookup(svc.Doc, "metadata", "name")
		name, _ := nameAny.(string)
		selectorAny, _ := lookup(svc.Doc, "spec", "selector", "app.kubernetes.io/name")
		targetApp, _ := selectorAny.(string)
		ports := servicePorts(svc.Doc)
		svcPortIndex[name] = ports

		for portNum, targetPort := range ports {
			switch tp := targetPort.(type) {
			case string:
				if _, ok := deployPortsByName[targetApp][tp]; !ok {
					t.Errorf("Service %s port %d targetPort %q not exposed by Deployment %s", name, portNum, tp, targetApp)
				}
			default:
				if tpNum, ok := toInt(tp); ok {
					if _, exists := deployPortsByNum[targetApp][tpNum]; !exists {
						t.Errorf("Service %s port %d targetPort %d not exposed by Deployment %s", name, portNum, tpNum, targetApp)
					}
				}
			}
		}
	}

	// Verify all internal cross-service addresses configured in Deployments match real Services & ports.
	crossServiceEnvs := []string{
		"VOD_GRPC_ADDR",
		"LIVE_GRPC_ADDR",
		"GSLB_GRPC_ADDR",
		"DRM_GRPC_ADDR",
		"INTERACT_GRPC_ADDR",
		"QOE_GRPC_ADDR",
		"SRS_API_URL",
		"SRS_HTTP_URL",
		"LIVEKIT_URL",
	}
	for _, dep := range docsOfKind(artifacts.yamlDocs, "Deployment") {
		depNameAny, _ := lookup(dep.Doc, "metadata", "name")
		depName, _ := depNameAny.(string)
		env, _, ok := deploymentContainerEnv(dep.Doc)
		if !ok {
			continue
		}
		for _, key := range crossServiceEnvs {
			val := envValue(env, key)
			if val == "" || strings.HasPrefix(val, ":") {
				continue
			}
			targetSvc, targetPort, parsed := parseHostPortTarget(val)
			if !parsed {
				t.Errorf("Deployment %s env %s=%q cannot be parsed as host:port", depName, key, val)
				continue
			}
			ports, exists := svcPortIndex[targetSvc]
			if !exists {
				t.Errorf("Deployment %s env %s=%q targets unknown Service %q", depName, key, val, targetSvc)
				continue
			}
			if _, portOpen := ports[targetPort]; !portOpen {
				t.Errorf("Deployment %s env %s=%q targets %s:%d, but Service %s only exposes %v",
					depName, key, val, targetSvc, targetPort, targetSvc, ports)
			}
		}
	}

	// Verify every APISIX upstream node maps to an exposed K8s Service + port (including srs-origin:8080).
	apisixDocs := docsInFile(artifacts.yamlDocs, "apisix/routes.yaml")
	if len(apisixDocs) == 0 {
		t.Fatal("apisix/routes.yaml missing")
	}
	routesAny, _ := lookup(apisixDocs[0].Doc, "routes")
	routes, _ := routesAny.([]any)
	for _, rAny := range routes {
		route, ok := rAny.(map[string]any)
		if !ok {
			continue
		}
		id, _ := lookup(route, "id")
		nodesAny, _ := lookup(route, "upstream", "nodes")
		nodes, _ := nodesAny.(map[string]any)
		for nodeAddr := range nodes {
			targetSvc, targetPort, parsed := parseHostPortTarget(nodeAddr)
			if !parsed {
				t.Errorf("APISIX route %v has unparseable upstream node %q", id, nodeAddr)
				continue
			}
			ports, exists := svcPortIndex[targetSvc]
			if !exists {
				t.Errorf("APISIX route %v upstream %q targets unknown K8s Service %q", id, nodeAddr, targetSvc)
				continue
			}
			if _, portOpen := ports[targetPort]; !portOpen {
				t.Errorf("APISIX route %v upstream %q targets port %d not exposed by Service %s", id, nodeAddr, targetPort, targetSvc)
			}
		}
	}
}

func TestK8sProbesMetricsAndSRSMediaPolicyParity(t *testing.T) {
	artifacts := loadDeployArtifacts(t)

	goDeployments := []string{
		"bff-web", "media-vod", "live-ctrl", "gslb-cdn", "drm-license", "interact", "qoe-ingest",
		"transcode-worker", "worker-fast-cpu", "worker-hq-gpu",
	}
	for _, name := range goDeployments {
		dep, ok := findNamedDoc(artifacts.yamlDocs, "Deployment", name)
		if !ok {
			t.Fatalf("missing Go Deployment %s", name)
		}
		portsByName, _, ok := deploymentContainerPorts(dep.Doc)
		if !ok {
			t.Fatalf("Deployment %s missing ports", name)
		}
		if portsByName["metrics"] != 9090 {
			t.Errorf("Deployment %s metrics containerPort = %d, want 9090", name, portsByName["metrics"])
		}
		containersAny, _ := lookup(dep.Doc, "spec", "template", "spec", "containers")
		container := containersAny.([]any)[0].(map[string]any)
		for probeName, wantPath := range map[string]string{
			"readinessProbe": "/healthz",
			"livenessProbe":  "/livez",
		} {
			httpGetAny, ok := lookup(container, probeName, "httpGet")
			if !ok {
				t.Errorf("Deployment %s %s must use httpGet %s", name, probeName, wantPath)
				continue
			}
			path, _ := lookup(httpGetAny, "path")
			if path != wantPath {
				t.Errorf("Deployment %s %s path = %v, want %s", name, probeName, path, wantPath)
			}
			portRef, _ := lookup(httpGetAny, "port")
			if portStr, ok := portRef.(string); ok {
				if _, exists := portsByName[portStr]; !exists {
					t.Errorf("Deployment %s %s references unknown containerPort name %q", name, probeName, portStr)
				}
			}
		}
	}

	// Verify srs-origin NetworkPolicy allows APISIX / live-ctrl ingress on HTTP media port 8080.
	srsNetpol, ok := findNamedDoc(artifacts.yamlDocs, "NetworkPolicy", "srs-internal-control")
	if !ok {
		t.Fatal("media-edge.yaml missing NetworkPolicy srs-internal-control")
	}
	rendered := fmt.Sprint(srsNetpol.Doc)
	for _, token := range []string{"8080", "apisix-gateway", "ingress-apisix", "1985"} {
		if !strings.Contains(rendered, token) {
			t.Errorf("srs-internal-control NetworkPolicy missing required token %q", token)
		}
	}
}
