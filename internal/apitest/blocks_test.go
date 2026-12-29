package apitest

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestReadBlocks(t *testing.T) {
	RunReadBlocks(t, func(*testing.T) Open {
		m := NewMem("test")
		return func(_ *testing.T, g Grant) api.Drive { return m.Open(g) }
	})
}
