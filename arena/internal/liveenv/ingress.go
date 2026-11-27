package liveenv

import (
	"github.com/psekashyap/odys/arena/internal/config"
)

// externalOnlyIngress proves, from the materialized world's private
// dependency graph, that the traffic ingress receives external requests
// only: every ingress service is one the world maps, and no service calls it
// or routes to it. Only then do the ingress counters measure the workload
// the generator drove and nothing else; internal service-to-service requests
// must never be read as realized external load (FC-P3-01). Anything the
// graph cannot show is unproven. The graph is evaluator material: it stays
// out of the collection half (collect.go) and never reaches collector
// material.
func externalOnlyIngress(ingress []string, slots map[string]config.SlotGroundTruth) bool {
	if len(ingress) == 0 || len(slots) == 0 {
		return false
	}
	isIngress := make(map[string]bool, len(ingress))
	for _, s := range ingress {
		if _, mapped := slots[s]; !mapped {
			return false
		}
		isIngress[s] = true
	}
	for _, service := range slots {
		for _, target := range service.Calls {
			if isIngress[target] {
				return false
			}
		}
		for _, targets := range service.Routes {
			for _, target := range targets {
				if isIngress[target] {
					return false
				}
			}
		}
	}

	return true
}
