package app

import (
	"fmt"
	"testing"
)

func TestAIGuardKeywordCacheIsBoundedAcrossConfigChanges(t *testing.T) {
	for i := 0; i < 1200; i++ {
		if re := aiGuardKeywordRegex(fmt.Sprintf("keyword %d", i)); re == nil {
			t.Fatal("valid keyword rejected")
		}
	}
	aiGuardKeywordMu.RLock()
	defer aiGuardKeywordMu.RUnlock()
	if got := len(aiGuardKeywordCache); got > 512 {
		t.Fatalf("keyword cache grew to %d entries across config changes, want <= 512", got)
	}
}
