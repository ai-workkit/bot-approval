-- 게시기가 실행하는 액션의 서명한 승인 문서. 게시기가 API로 읽어 가고 제안 기한이 지나면 지운다.
-- 문서에는 제안 내용이 들어 있다. bot-guard가 실행하는 액션의 문서는 두지 않는다.
CREATE TABLE approval_envelopes (
    proposal_id text  PRIMARY KEY REFERENCES approval_proposals (id),
    envelope    bytea NOT NULL
);
