package store

import (
	"testing"

	"github.com/bonito-labs/drive/internal/apitest"
)

func TestReadBlocks(t *testing.T) {
	apitest.RunReadBlocks(t, func(t *testing.T) apitest.Open { return suite(fresh(t)) })
}
