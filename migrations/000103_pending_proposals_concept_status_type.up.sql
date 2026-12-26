-- Adds 'concept_status' to the pending_proposals.type allowlist: the weekly
-- concept review creates a proposal instead of changing the concept, and the
-- status changes only when the user accepts it. [F1224-690]
ALTER TABLE pending_proposals
    DROP CONSTRAINT IF EXISTS pending_proposals_type_check;

ALTER TABLE pending_proposals
    ADD CONSTRAINT pending_proposals_type_check
    CHECK (type IN ('goal','project','task','concept','knowledge','playbook','decision','concept_status'));
