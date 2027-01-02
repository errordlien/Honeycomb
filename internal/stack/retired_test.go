package stack

import (
	"context"
	"strings"
	"testing"
)

func TestARetiredBridgeCantBeAdded(t *testing.T) {
	err := versionManager(t).AddBridge(context.Background(), NewBridge{ID: "wechat", Type: "wechat"}, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "can't be added") {
		t.Fatalf("got %v", err)
	}
}
