-- 거절한 사람이 카드에서 고른 이유의 코드. 고르지 않았거나 열이 생기기 전의 거절은 빈 값이다.
ALTER TABLE approval_proposals ADD COLUMN rejected_reason text NOT NULL DEFAULT '';
