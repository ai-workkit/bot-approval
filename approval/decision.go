package approval

import "time"

const (
	refusalSignFailed     = "sign_failed"
	refusalDeliveryFailed = "delivery_failed"
)

// Decision은 온톨로지의 제안 기록에 남길 결정 하나다.
type Decision struct {
	Kind    EventKind // approval, rejected, signed, failed
	Actor   string    // approval과 rejected
	Role    string    // 클릭할 때 확인한 역할. 정책 승인이면 빈 값
	Refusal string    // failed의 이유, rejected에서 고른 이유. 고르지 않았으면 빈 값
	At      time.Time
}

// Decisions는 지금까지의 결정을 일어난 순서로 돌려준다. 결정은 뒤에만 늘어나므로 번호로 어디까지 보냈는지 셀 수 있다.
// 결정을 따로 저장하지 않는다. 승인 상태를 커밋한 것이 곧 보낼 것을 적은 것이다.
// 선점하고 결과를 적지 못한 제안은 서명했는지 알 수 없어 승인까지만 돌려준다.
func (s State) Decisions() []Decision {
	var out []Decision
	for i, who := range s.Approvers {
		out = append(out, Decision{Kind: EventApproval, Actor: who, Role: s.Roles[i], At: s.ApprovedAt[i]})
	}
	switch {
	case s.Rejected:
		out = append(out, Decision{Kind: EventRejected, Actor: s.RejectedBy, Role: s.RejectedRole, Refusal: s.RejectedReason, At: s.RejectedAt})
	case s.Finished && s.RunErr != "":
		// 발급기를 단 게이트가 선점 뒤에 실패하는 일은 서명뿐이다. 오류 문구에는 값이 섞일 수 있어 보내지 않는다.
		out = append(out, Decision{Kind: EventFailed, Refusal: refusalSignFailed, At: s.FinishedAt})
	case s.Finished:
		out = append(out, Decision{Kind: EventSigned, At: s.FinishedAt})
	}
	if !s.DeliveryFailedAt.IsZero() {
		out = append(out, Decision{Kind: EventFailed, Refusal: refusalDeliveryFailed, At: s.DeliveryFailedAt})
	}
	return out
}
