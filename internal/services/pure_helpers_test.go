package services

import (
	"testing"
)

func TestExchangeMappingFallback(t *testing.T) {
	// Unknown codes fall through unchanged (the map-miss branch).
	if got := toOrderExchange("ZZZ"); got != "ZZZ" {
		t.Errorf("toOrderExchange(ZZZ) = %q, want ZZZ", got)
	}
}
