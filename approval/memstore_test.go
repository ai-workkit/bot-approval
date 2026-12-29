package approval_test

import (
	"testing"

	"github.com/ai-workkit/bot-approval/approval"
	"github.com/ai-workkit/bot-approval/approval/storetest"
)

func TestMemStore(t *testing.T) {
	storetest.Run(t, func(*testing.T) approval.Store { return approval.NewMemStore() })
}
