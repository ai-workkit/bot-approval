package card

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxEvidenceValue = 500   // 값 하나에서 보이는 바이트
	maxEvidenceBytes = 24000 // 근거의 글을 모두 합한 바이트

	evidencePrefix       = "evidence:"
	evidenceBoundaryText = "신뢰 안 됨: 출처에서 읽은 글자. 실행 내용은 승인 카드에서 봄"
)

// EvidenceState는 제안한 뒤 근거가 어떻게 됐는지다.
type EvidenceState string

const (
	EvidenceChanged     EvidenceState = "changed"
	EvidenceDeleted     EvidenceState = "deleted"
	EvidenceUnavailable EvidenceState = "unavailable" // 없거나 볼 수 없음. 둘을 구분하지 않는다
	EvidenceSame        EvidenceState = "same"
)

// evidenceStates는 보이는 순서다. 길이 상한에 걸리면 뒤가 빠지므로 그대로인 근거를 마지막에 둔다.
var evidenceStates = []struct {
	state EvidenceState
	text  string
}{
	{EvidenceChanged, "바뀜"}, {EvidenceDeleted, "출처에서 지워짐"},
	{EvidenceUnavailable, "없거나 볼 수 없음"}, {EvidenceSame, "그대로"},
}

// Evidence는 제안의 근거 하나를 한 사람이 볼 수 있는 만큼 읽은 것이다.
type Evidence struct {
	State      EvidenceState
	Type, ID   string
	ObservedAt time.Time `json:"-"` // 다시 읽기만 해도 바뀌어 해시에 넣지 않는다
	Stale      *bool     // nil이면 신선도를 알 수 없음
	Changed    []string
	Omitted    []string // 값을 받지 않은 속성
	Now, Then  map[string]jsontext.Value
}

// EvidenceView는 근거를 보일 승인 클릭 하나다.
type EvidenceView struct {
	ProposalID, CardSHA256 string
	Action, Target         string
	Viewer                 string
	Again                  bool // 앞에서 본 뒤 근거가 바뀌어 다시 보임
}

// EvidenceSHA256은 이 사람에게 이 카드의 근거로 보인 것의 해시다. 잘라서 보이지 않은 값도 들어간다.
func (v EvidenceView) EvidenceSHA256(evidence []Evidence) (string, error) {
	b, err := json.Marshal([]any{v.Viewer, v.CardSHA256, v.ProposalID, evidence}, json.Deterministic(true), json.FormatNilMapAsNull(true))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte("ai-workkit/approval-evidence\x00"), b...))
	return hex.EncodeToString(sum[:]), nil
}

// ConfirmValue는 근거를 본 뒤 누르는 승인 버튼의 값 `evidence:<근거 해시>:<카드 버튼 값>`이다. 최대 267바이트.
func ConfirmValue(evidenceSHA256, buttonValue string) string {
	return evidencePrefix + evidenceSHA256 + ":" + buttonValue
}

// ParseApproveValue는 승인 버튼의 값을 읽는다. 카드의 버튼이면 evidenceSHA256이 빈 값이다.
func ParseApproveValue(value string) (evidenceSHA256, cardSHA256, proposalID string, err error) {
	rest, confirm := strings.CutPrefix(value, evidencePrefix)
	if confirm {
		if len(rest) <= hashLen || !hashRE.MatchString(rest[:hashLen]) || rest[hashLen] != ':' {
			return "", "", "", fmt.Errorf("%w: 근거 해시 자리", ErrBadButtonValue)
		}
		evidenceSHA256, rest = rest[:hashLen], rest[hashLen+1:]
	}
	if cardSHA256, proposalID, err = ParseButtonValue(rest); err != nil {
		return "", "", "", err
	}
	return evidenceSHA256, cardSHA256, proposalID, nil
}

// NewEvidence는 누른 사람에게만 보일 메시지다. 값이 들어 있어 방에 올리면 못 보는 사람에게도 보인다.
// 카드와 달리 Slack 상한에 맞게 줄이고, 줄인 곳을 글로 알린다.
func NewEvidence(v EvidenceView, evidence []Evidence) (Message, error) {
	sum, err := v.EvidenceSHA256(evidence)
	if err != nil {
		return Message{}, fmt.Errorf("근거 해시: %w", err)
	}
	const title = "승인 전 근거 확인"
	header := plain(title)
	intro := []string{"아직 승인하지 않음. 아래 버튼을 눌러야 승인됨"}
	if v.Again {
		intro = append(intro, "앞에서 본 뒤 근거가 바뀌어 다시 보임")
	}
	intro = append(intro, evidenceLine("동작", escapeInline(v.Action)), evidenceLine("대상", escapeInline(v.Target)),
		"제안 ID: "+escapeInline(v.ProposalID))
	lines, cut := evidenceLines(evidence)
	intro = append(intro, evidenceSummary(evidence)...)
	if cut > 0 {
		intro = append(intro, fmt.Sprintf("길이 상한을 넘어 아래에서 %d줄을 뺌", cut))
	}
	blocks := append([]Block{{Type: "header", Text: &header}}, sections(intro)...)
	if len(lines) > 0 {
		blocks = append(blocks, Block{Type: "divider"})
		blocks = append(blocks, sections([]string{evidenceBoundaryText})...)
		blocks = append(blocks, sections(lines)...)
	}
	blocks = append(blocks, Block{Type: "actions", Elements: []Element{{
		Type: "button", Text: plain("근거를 확인했고 승인"), ActionID: ActionApprove,
		Value: ConfirmValue(sum, ButtonValue(v.CardSHA256, v.ProposalID)),
	}}})
	if err := checkLimits(blocks); err != nil {
		return Message{}, err
	}
	return Message{Text: title, Blocks: blocks}, nil
}

func evidenceSummary(evidence []Evidence) []string {
	if len(evidence) == 0 {
		return []string{"근거: 없음. 봇이 근거를 적지 않은 제안임"}
	}
	count := map[EvidenceState]int{}
	stale, omitted := 0, 0
	for _, e := range evidence {
		count[e.State]++
		if e.Stale != nil && *e.Stale {
			stale++
		}
		if len(e.Omitted) > 0 {
			omitted++
		}
	}
	var parts []string
	for _, s := range evidenceStates {
		if count[s.state] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", s.text, count[s.state]))
		}
	}
	lines := []string{fmt.Sprintf("근거 %d개: %s", len(evidence), strings.Join(parts, ", "))}
	if stale > 0 {
		lines = append(lines, fmt.Sprintf("오래된 근거: %d개. 지금 값이 출처와 다를 수 있음", stale))
	}
	if omitted > 0 {
		lines = append(lines, fmt.Sprintf("값을 뺀 속성이 있는 근거: %d개", omitted))
	}
	return lines
}

// evidenceLines는 근거의 줄과 상한을 넘어 뺀 줄의 수다. 번호는 제안에 적힌 순서다.
func evidenceLines(evidence []Evidence) (lines []string, cut int) {
	size := 0
	for _, s := range evidenceStates {
		for i, e := range evidence {
			if e.State != s.state {
				continue
			}
			for _, line := range append([]string{fmt.Sprintf("■ 근거 %d: %s", i+1, s.text)}, e.lines()...) {
				if cut > 0 || size+len(line)+1 > maxEvidenceBytes {
					cut++
					continue
				}
				size += len(line) + 1
				lines = append(lines, line)
			}
		}
	}
	return lines, cut
}

func (e Evidence) lines() []string {
	if e.State == EvidenceUnavailable {
		return nil
	}
	lines := []string{
		evidenceLine("유형", escapeInline(e.Type)), evidenceLine("ID", escapeInline(e.ID)),
		"읽은 때: " + e.ObservedAt.UTC().Format(time.RFC3339),
	}
	switch {
	case e.State == EvidenceDeleted:
	case e.Stale == nil:
		lines = append(lines, "신선도: 알 수 없음. 출처와 다시 맞추지 않는 객체임")
	case *e.Stale:
		lines = append(lines, "신선도: 오래됨. 지금 값이 출처와 다를 수 있음")
	}
	if e.Then == nil {
		lines = append(lines, "제안 때의 값을 찾지 못함")
	}
	add := func(name, when string, values map[string]jsontext.Value) {
		if value, ok := values[name]; ok {
			lines = append(lines, evidenceLine(escapeInline(name)+when, valueText(value)))
		} else if values != nil {
			lines = append(lines, escapeInline(name)+when+": 없음")
		}
	}
	names := maps.Clone(e.Then)
	if e.Now != nil {
		names = maps.Clone(e.Now)
		maps.Copy(names, e.Then)
	}
	var same, hidden, masked []string
	for _, name := range slices.Sorted(maps.Keys(names)) {
		switch {
		case e.State == EvidenceDeleted:
			add(name, " 제안 때", e.Then)
		case slices.Contains(e.Changed, name):
			add(name, " 지금", e.Now)
			add(name, " 제안 때", e.Then)
		default:
			same = append(same, name)
		}
	}
	for _, name := range same {
		add(name, "", e.Now)
	}
	for _, name := range e.Changed {
		if _, shown := names[name]; !shown {
			hidden = append(hidden, escapeInline(name))
		}
	}
	for _, name := range e.Omitted {
		if !slices.Contains(e.Changed, name) {
			masked = append(masked, escapeInline(name))
		}
	}
	if len(hidden) > 0 {
		lines = append(lines, evidenceLine("바뀌었지만 값을 받지 못한 속성", strings.Join(hidden, ", ")))
	}
	if len(masked) > 0 {
		lines = append(lines, evidenceLine("값을 받지 못한 속성(가림이나 큰 값)", strings.Join(masked, ", ")))
	}
	return lines
}

// valueText는 JSON 값의 글이다. 문자열은 따옴표로 감싸 숫자나 null과 구분한다.
func valueText(value jsontext.Value) string {
	var s string
	if value.Kind() == '"' && json.Unmarshal(value, &s) == nil {
		return `"` + escapeInline(s) + `"`
	}
	return escapeInline(string(value))
}

// evidenceLine은 이스케이프한 값을 라벨 뒤에 둔다. 길면 앞만 남기고 라벨에 적는다.
func evidenceLine(label, escaped string) string {
	if len(escaped) <= maxEvidenceValue {
		return label + ": " + escaped
	}
	cut := maxEvidenceValue
	for !utf8.RuneStart(escaped[cut]) {
		cut--
	}
	return fmt.Sprintf("%s(%d바이트 중 앞 %d바이트만 보임): %s", label, len(escaped), cut, escaped[:cut])
}
