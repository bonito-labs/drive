package mcp

import (
	"context"
	"fmt"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRefusalWrappedContextErrors(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "The request was canceled."},
		{context.DeadlineExceeded, "That took too long. Narrow it and try again."},
	} {
		result := refusal(fmt.Errorf("opening drive: %w", tc.err))
		if !result.IsError || len(result.Content) != 1 {
			t.Fatalf("%v: expected a single tool error, got %+v", tc.err, result)
		}
		if got := result.Content[0].(*sdk.TextContent).Text; got != tc.want {
			t.Errorf("%v: got %q, want %q", tc.err, got, tc.want)
		}
	}
}
