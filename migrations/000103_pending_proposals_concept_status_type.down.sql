-- Removes 'concept_status'. Its rows go first: the old constraint cannot be
-- added while they exist. [F1224-690]
DELETE FROM pending_proposals WHERE type = 'concept_status';

ALTER TABLE pending_proposals
    DROP CONSTRAINT IF EXISTS pending_proposals_type_check;

ALTER TABLE pending_proposals
    ADD CONSTRAINT pending_proposals_type_check
    CHECK (type IN ('goal','project','task','concept','knowledge','playbook','decision'));
