-- 결정을 온톨로지에 보내는 데 필요한 값. 보낼 결정은 승인 상태에서 만들고 어디까지 보냈는지만 적는다.
-- rejected_role: 거절한 사람이 클릭할 때 가졌던 역할. 열이 생기기 전의 거절은 빈 값이다.
-- delivery_failed_at: 서명한 승인 문서를 넘기지 못한 때.
-- decisions_done: 보내기를 끝낸 결정의 수. decision_refusal: 온톨로지가 받지 않은 마지막 결정과 코드.
ALTER TABLE approval_proposals
    ADD COLUMN rejected_role text NOT NULL DEFAULT '',
    ADD COLUMN delivery_failed_at bigint NOT NULL DEFAULT 0,
    ADD COLUMN decisions_done integer NOT NULL DEFAULT 0,
    ADD COLUMN decision_refusal text NOT NULL DEFAULT '';
