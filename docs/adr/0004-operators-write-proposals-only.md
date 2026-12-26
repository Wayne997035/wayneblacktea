---
status: accepted
---

# Standing operators write proposals only, outside the Capability Gateway

## Context

Decision D-006 (`docs/wbt-3.0/00-foundation/02_LOCKED_DECISIONS.md`) says that all side effects pass the Capability Gateway, so an operator must not write around it.

The standing operators take over four weekly jobs that write pending proposals. The Gateway cannot carry those writes as it is: its policy matrix always denies an operator a `WRITE_REVERSIBLE` action, and only the conversation can send an action to the user for approval. There is nobody to ask when an operator runs on its schedule.

## Decision

The only write of an operator is the creation of a proposal awaiting confirmation. The proposal queue is its consent gate: nothing reaches knowledge or playbooks until the user accepts it (the "Proposals gate" rule in the root `CLAUDE.md`).

Each such write leaves a row in `runtime_actions`. That row is a record, not an authorization. The policy matrix is not changed.

## What keeps it that way

- `TestOperator_CannotGrantItselfCapability_NorLowerPolicy` (`internal/scheduler/operator_guard_test.go`).
- The manifests are constants in code.
- No route can change a limit, a capability list or a prompt.

## Consequences

- These writes are made without a policy evaluation.
- The audit trail shows them as actions with no approval.

## When to revisit

If an operator is to make any write other than a proposal, it MUST go through the Capability Gateway, the policy matrix has to change with it, and the change needs its own security review.

Ticket: F1224-609.
