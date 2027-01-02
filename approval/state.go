package approval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"time"
)

var (
	ErrProposalUnavailable = errors.New("제안 내용을 읽지 못함")
	ErrProposalChanged     = errors.New("제안 내용이 접수 때와 다름")
)

// State는 bot-approval이 원본인 승인 상태다. 제안 내용은 담지 않는다.
type State struct {
	ID            string
	Required      int
	ExpiresAt     time.Time
	CardSHA256    string
	ContentSHA256 string

	Approvers  []string // 승인한 순서
	Roles      []string // Approvers와 같은 순서의 role_at_decision
	Rejected   bool
	RejectedBy string
	Claimed    bool
	Finished   bool
	RunErr     string

	// 아래는 Decisions와 보내는 쪽이 쓴다. 일어나지 않은 일의 시각은 제로값이다.
	ApprovedAt       []time.Time // Approvers와 같은 순서
	RejectedRole     string
	RejectedReason   string // 고른 이유의 코드. 없으면 빈 값
	RejectedAt       time.Time
	FinishedAt       time.Time
	DeliveryFailedAt time.Time
	DecisionsDone    int // 온톨로지가 기록했거나 받지 않겠다고 답한 결정의 수
}

// StateStore는 상태만 보관한다. Create는 State의 앞 다섯 필드만 저장한다.
// Create, Get, AddApproval, Reject, Finish의 규약은 Store와 같다.
type StateStore interface {
	Create(ctx context.Context, s State) error
	Get(ctx context.Context, id string) (State, error)
	AddApproval(ctx context.Context, id, approver, role string, at time.Time) (approvals int, claimed bool, err error)
	Reject(ctx context.Context, id, approver, role, reason string, at time.Time) error
	Finish(ctx context.Context, id string, runErr error, at time.Time) error
	// FailDelivery는 서명한 승인 문서를 실행기 쪽으로 넘기지 못했다고 적는다. 서명을 마친 제안에 한 번만 적을 수 있다.
	FailDelivery(ctx context.Context, id string, at time.Time) error
	// UnsentDecisions는 보내기를 끝내지 않은 결정이 있는 제안의 ID를 after 다음부터 순서대로 limit개까지 돌려준다.
	UnsentDecisions(ctx context.Context, after string, limit int) ([]string, error)
	// FinishDecision은 제안의 seq번째 결정을 보냈다고 적는다. refusal은 온톨로지가 받지 않았을 때의 이유다.
	// 앞의 결정이 남았거나 이미 적었으면 아무것도 바꾸지 않는다.
	FinishDecision(ctx context.Context, id string, seq int, refusal string) error
}

// ProposalSource는 제안 내용의 원본이다. Required, ExpiresAt, CardSHA256은 쓰이지 않는다.
type ProposalSource interface {
	Proposal(ctx context.Context, id string) (Proposal, error)
}

// JoinedStore는 상태와 내용을 합쳐 Store로 보인다. StateStore를 품어 나머지 메서드를 그대로 넘긴다.
type JoinedStore struct {
	StateStore
	source ProposalSource
}

var _ Store = (*JoinedStore)(nil)

// NewJoinedStore는 상태 저장소와 제안 원본을 묶는다.
func NewJoinedStore(states StateStore, source ProposalSource) (*JoinedStore, error) {
	if states == nil || source == nil {
		return nil, errors.New("상태 저장소와 제안 원본이 모두 필요함")
	}
	return &JoinedStore{StateStore: states, source: source}, nil
}

// ContentSHA256은 DB에 두지 않는 값의 해시다. UTF-8이 아닌 문자열이 있으면 오류다.
// 이어 붙이지 않고 JSON 배열로 직렬화해 필드 경계가 섞이지 않게 한다.
func (p Proposal) ContentSHA256() (string, error) {
	b, err := json.Marshal([]string{p.ID, p.Action, p.Target, p.Reason, p.RequestedBy, p.BoundSHA, p.TraceParent})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("ai-workkit/approval-proposal\x00"), b...))
	return hex.EncodeToString(sum[:]), nil
}

// Create는 내용의 해시와 승인 조건만 저장한다.
func (j *JoinedStore) Create(ctx context.Context, p Proposal) error {
	sum, err := p.ContentSHA256()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidProposal, err)
	}
	return j.StateStore.Create(ctx, State{
		ID: p.ID, Required: p.Required, ExpiresAt: p.ExpiresAt, CardSHA256: p.CardSHA256, ContentSHA256: sum,
	})
}

// Get은 원본의 내용이 접수 때와 같을 때만 Record를 돌려준다.
// 승인 수, 기한, 카드 해시는 원본이 아니라 접수 때 저장한 값을 쓴다.
func (j *JoinedStore) Get(ctx context.Context, id string) (Record, error) {
	s, err := j.StateStore.Get(ctx, id)
	if err != nil {
		return Record{}, err
	}
	p, err := j.source.Proposal(ctx, id)
	if err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrProposalUnavailable, err)
	}
	sum, err := p.ContentSHA256()
	if err != nil {
		return Record{}, fmt.Errorf("%w: %v", ErrProposalChanged, err)
	}
	if sum != s.ContentSHA256 {
		return Record{}, ErrProposalChanged
	}
	p.Required, p.ExpiresAt, p.CardSHA256 = s.Required, s.ExpiresAt, s.CardSHA256
	return Record{
		Proposal: p, Approvers: s.Approvers, Roles: s.Roles, Rejected: s.Rejected, RejectedBy: s.RejectedBy,
		Claimed: s.Claimed, Finished: s.Finished, RunErr: s.RunErr,
	}, nil
}
