package apitest

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestMemLinks(t *testing.T) {
	RunLinks(t, func(*testing.T) Open {
		m := NewMem("test")
		return func(_ *testing.T, g Grant) api.Drive { return m.Open(g) }
	})
}
