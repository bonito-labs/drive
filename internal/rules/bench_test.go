package rules_test

import (
	"testing"

	"github.com/bonito-labs/drive/internal/rules"
)

func BenchmarkSteers(b *testing.B) {
	for b.Loop() {
		rules.Steers("projects/website/src/components/Button.tsx")
	}
}
