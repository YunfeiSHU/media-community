package media

import (
	"net"
	"strings"
	"sync/atomic"

	"github.com/example/media-platform/internal/live/config"
)

type compiledEdge struct {
	node   config.EdgeNode
	nets   []*net.IPNet
	weight int
}

// EdgeScheduler 基于 Region 提示、客户端 IP CIDR 与健康权重执行轻量 GSLB 边缘节点调度。
type EdgeScheduler struct {
	edges []compiledEdge
	rr    atomic.Uint64
}

// NewEdgeScheduler 预编译边缘节点的 CIDR 路由表，过滤 healthy=false 的摘除节点。
func NewEdgeScheduler(nodes []config.EdgeNode) *EdgeScheduler {
	s := &EdgeScheduler{edges: make([]compiledEdge, 0, len(nodes))}
	for _, n := range nodes {
		if n.Healthy != nil && !*n.Healthy {
			continue
		}
		weight := n.Weight
		if weight <= 0 {
			weight = 1
		}
		var nets []*net.IPNet
		for _, cidr := range n.CIDRs {
			if _, ipNet, err := net.ParseCIDR(strings.TrimSpace(cidr)); err == nil {
				nets = append(nets, ipNet)
			}
		}
		s.edges = append(s.edges, compiledEdge{
			node:   n,
			nets:   nets,
			weight: weight,
		})
	}
	return s
}

// Select 按优先级选出最优边缘节点：显式 Region 提示 -> 客户端 CIDR 匹配 -> 全网健康节点加权轮询。
func (s *EdgeScheduler) Select(clientIP, regionHint string) (config.EdgeNode, bool) {
	if s == nil || len(s.edges) == 0 {
		return config.EdgeNode{}, false
	}

	if hint := strings.TrimSpace(regionHint); hint != "" {
		var matched []compiledEdge
		for _, e := range s.edges {
			if strings.EqualFold(strings.TrimSpace(e.node.Region), hint) {
				matched = append(matched, e)
			}
		}
		if len(matched) > 0 {
			return s.pickWeighted(matched), true
		}
	}

	if ip := net.ParseIP(strings.TrimSpace(clientIP)); ip != nil {
		var matched []compiledEdge
		for _, e := range s.edges {
			for _, ipNet := range e.nets {
				if ipNet.Contains(ip) {
					matched = append(matched, e)
					break
				}
			}
		}
		if len(matched) > 0 {
			return s.pickWeighted(matched), true
		}
	}

	return s.pickWeighted(s.edges), true
}

func (s *EdgeScheduler) pickWeighted(candidates []compiledEdge) config.EdgeNode {
	if len(candidates) == 1 {
		return candidates[0].node
	}
	totalWeight := 0
	for _, c := range candidates {
		totalWeight += c.weight
	}
	slot := int(s.rr.Add(1)-1) % totalWeight
	acc := 0
	for _, c := range candidates {
		acc += c.weight
		if slot < acc {
			return c.node
		}
	}
	return candidates[0].node
}
