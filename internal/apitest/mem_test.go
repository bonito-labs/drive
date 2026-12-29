package apitest

import (
	"testing"

	"github.com/bonito-labs/drive/internal/api"
)

func TestMem(t *testing.T) {
	Run(t, GrantByPath, func(*testing.T) Open {
		m := NewMem("test")
		return func(_ *testing.T, g Grant) api.Drive { return m.Open(g) }
	})
}
