-- 승인한 사람이 클릭할 때 가졌던 역할(role_at_decision). 열이 생기기 전의 승인은 빈 값이다.
ALTER TABLE approval_approvers ADD COLUMN role_at_decision text NOT NULL DEFAULT '';
