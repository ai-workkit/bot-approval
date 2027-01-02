package card

import (
	"fmt"
	"slices"
	"strings"
)

// 정해진 이유만 받는다. 사람이 쓴 글에는 개인정보나 지시문이 섞일 수 있다.
// 코드는 온톨로지의 결정 기록 API와 맞춘 값이다. 글을 바꾸면 signature의 템플릿 번호를 새로 만든다.
var rejectReasons = []struct{ code, text string }{
	{"wrong_target", "대상이 틀림"},
	{"weak_evidence", "근거가 틀리거나 모자람"},
	{"already_done", "이미 처리함"},
	{"not_needed", "필요 없음"},
	{"bad_timing", "지금은 안 됨"},
	{"other", "그 밖"},
}

const (
	maxOptionValue = 150 // Slack의 option.value 상한
	maxReasonLen   = 13  // weak_evidence

	// MaxReasonProposalID는 이유를 고르는 메뉴에 담을 수 있는 제안 ID의 바이트 수다.
	MaxReasonProposalID = maxOptionValue - maxReasonLen - 1 - hashLen - 1
)

// RejectValue는 메뉴에서 고른 값 `<이유 코드>:<카드 버튼 값>`이다.
func RejectValue(reason, buttonValue string) string { return reason + ":" + buttonValue }

// ParseRejectValue는 RejectValue의 역이다. 모르는 코드는 ErrBadButtonValue다.
func ParseRejectValue(value string) (reason, cardSHA256, proposalID string, err error) {
	reason, rest, _ := strings.Cut(value, ":")
	if !slices.ContainsFunc(rejectReasons, func(r struct{ code, text string }) bool { return r.code == reason }) {
		return "", "", "", fmt.Errorf("%w: 모르는 거절 이유", ErrBadButtonValue)
	}
	if cardSHA256, proposalID, err = ParseButtonValue(rest); err != nil {
		return "", "", "", err
	}
	return reason, cardSHA256, proposalID, nil
}

// rejectMenu는 고르는 순간 거절되는 메뉴다. action_id가 거절 버튼과 같아 관문이 같은 길로 넘긴다.
func rejectMenu(buttonValue string) Element {
	placeholder := plain("거절(이유 고르기)")
	menu := Element{Type: "static_select", ActionID: ActionReject, Placeholder: &placeholder}
	for _, r := range rejectReasons {
		menu.Options = append(menu.Options, Option{Text: plain(r.text), Value: RejectValue(r.code, buttonValue)})
	}
	return menu
}
