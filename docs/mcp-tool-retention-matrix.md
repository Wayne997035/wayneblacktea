# MCP Tool Retention Matrix

Which of the 97 registered MCP tools have a reason to stay. A tool is a **candidate for
removal only when all four columns say no**; one yes keeps it. A candidate is a tool to
look at, not a tool to delete: removal needs its own change, and nothing is removed here.

`TestToolRetentionMatrix_MatchesRegisteredTools` compares the rows with a real
`ListTools()` call and recomputes every verdict from its four columns.

## Columns

Line numbers are as of the commit that last regenerated this file.

| Column | Yes means | Source |
|---|---|---|
| Wired | The tool is classified `USED` | `docs/mcp-tool-deprecation-manifest.md` §1 (`manifest:<line>`) |
| Planned | A phase 3-7 section of the 2.0 plan names it, or it is part of the skill domain | `git show b3882a2^:docs/internal/wayneblacktea-2.0-development-prompt.md` (`plan:<line>`); manifest §4 |
| Install path | `README.md`, `docs/install.md` or `docs/quickstart.md` names it | file and line in the cell |
| Called | At least one production call in the 30 days before 2026-12-24 | the query below, count in the cell |

```sql
SELECT tool_name, count(*)
FROM discipline_events
WHERE observed_at > now() - interval '30 days'
GROUP BY 1 ORDER BY 2 DESC;
```

Production telemetry covers one deployment. A local SQLite install keeps its own
`discipline_events`, and those calls are not counted: `sync_repo` shows 0 here but is
used by local installs, and its install-path column is what keeps it.

Note 1: `get_knowledge`, `update_goal`, `delete_goal`, `delete_project` and
`restore_project` are newer than the manifest. None is named in `mcpInstructions`, the
auto-log middleware, the scheduler or a workflow, so Wired is no.

## Matrix

| Tool | Wired | Planned | Install path | Called | Verdict |
|---|---|---|---|---|---|
| `add_knowledge` | yes (manifest:107, USED) | no | yes (README.md:99) | no (0) | keep |
| `add_procedural` | yes (manifest:108, USED) | no | no | no (0) | keep |
| `add_task` | yes (manifest:109, USED) | no | yes (README.md:93; docs/install.md:116,124) | yes (1712) | keep |
| `add_vision_item` | yes (manifest:110, USED) | no | yes (README.md:102) | yes (2) | keep |
| `analyze_agent_behavior` | no (manifest:111, LATENT) | no | no | no (0) | candidate |
| `analyze_recent_patterns` | no (manifest:112, LATENT) | no | no | no (0) | candidate |
| `apply_behavior_rules` | yes (manifest:113, USED) | no | no | no (0) | keep |
| `assemble_context` | yes (manifest:114, USED) | yes (plan:539) | no | no (0) | keep |
| `begin_task` | yes (manifest:115, USED) | no | yes (docs/install.md:124) | yes (13) | keep |
| `checkpoint_work` | yes (manifest:116, USED) | no | yes (docs/install.md:124) | no (0) | keep |
| `closeout_session_check` | yes (manifest:117, USED) | no | no | no (0) | keep |
| `complete_task` | yes (manifest:118, USED) | no | yes (docs/install.md:124,125) | yes (1451) | keep |
| `confirm_plan` | yes (manifest:119, USED) | no | yes (README.md:96; docs/install.md:117,124,128) | yes (11) | keep |
| `confirm_proposal` | yes (manifest:120, USED) | no | yes (README.md:165; docs/install.md:125) | yes (1) | keep |
| `confirm_proposals` | no (manifest:121, LATENT) | no | no | no (0) | candidate |
| `create_concept` | no (manifest:122, LATENT) | no | no | no (0) | candidate |
| `create_goal` | no (manifest:123, LATENT) | no | no | no (0) | candidate |
| `create_project` | no (manifest:124, LATENT) | no | yes (docs/install.md:114) | no (0) | keep |
| `delete_goal` | no (added after the manifest; see note 1) | no | no | no (0) | candidate |
| `delete_project` | no (added after the manifest; see note 1) | no | no | no (0) | candidate |
| `delete_task` | no (manifest:125, LATENT) | no | no | no (0) | candidate |
| `deprecate_behavior_rule` | yes (manifest:126, USED) | no | no | no (0) | keep |
| `detect_completion_candidates` | no (manifest:127, LATENT) | no | no | no (0) | candidate |
| `detect_unclosed_loops` | no (manifest:128, LATENT) | no | no | no (0) | candidate |
| `evaluate_outcome` | no (manifest:129, LATENT) | no | no | no (0) | candidate |
| `expand_tools` | yes (manifest:130, USED) | no | no | yes (72) | keep |
| `extract_skill` | no (manifest:131, UNREACHABLE(P4)) | yes (plan:596) | no | no (0) | keep |
| `find_failed_patterns` | no (manifest:132, LATENT) | no | no | no (0) | candidate |
| `finish_work` | yes (manifest:133, USED) | no | yes (docs/install.md:124,128) | no (0) | keep |
| `generate_project_status` | yes (manifest:134, USED) | no | no | no (0) | keep |
| `generate_reflection` | no (manifest:135, LATENT) | no | no | no (0) | candidate |
| `get_active_work` | no (manifest:136, LATENT) | no | yes (docs/install.md:124) | no (0) | keep |
| `get_due_reviews` | yes (manifest:137, USED) | no | no | no (0) | keep |
| `get_knowledge` | no (added after the manifest; see note 1) | no | no | yes (1) | keep |
| `get_latest_reflection` | no (manifest:138, LATENT) | no | no | no (0) | candidate |
| `get_project` | no (manifest:139, LATENT) | no | no | no (0) | candidate |
| `get_project_arch` | yes (manifest:140, USED) | no | no | yes (20) | keep |
| `get_task` | no (manifest:141, LATENT) | no | no | yes (616) | keep |
| `get_today_context` | yes (manifest:142, USED) | no | yes (README.md:87; docs/install.md:118) | yes (65) | keep |
| `get_upcoming_work` | no (manifest:143, LATENT) | no | no | no (0) | candidate |
| `get_work_session_trace` | no (manifest:144, LATENT) | no | no | no (0) | candidate |
| `initial_instructions` | yes (manifest:145, USED) | no | no | yes (1) | keep |
| `list_active_repos` | no (manifest:146, LATENT) | no | no | no (0) | candidate |
| `list_behavior_rules` | no (manifest:147, LATENT) | no | no | no (0) | candidate |
| `list_decisions` | yes (manifest:148, USED) | no | no | yes (349) | keep |
| `list_goals` | no (manifest:149, LATENT) | no | no | yes (2) | keep |
| `list_knowledge` | no (manifest:150, LATENT) | no | no | yes (6) | keep |
| `list_pending_proposals` | no (manifest:151, LATENT) | no | no | yes (2) | keep |
| `list_playbooks` | yes (manifest:152, USED) | no | no | no (0) | keep |
| `list_projects` | no (manifest:153, LATENT) | no | no | yes (2) | keep |
| `list_recent_outcomes` | no (manifest:154, LATENT) | no | no | no (0) | candidate |
| `list_recent_work_sessions` | no (manifest:155, LATENT) | no | no | no (0) | candidate |
| `list_reflections` | no (manifest:156, LATENT) | no | no | no (0) | candidate |
| `list_relevant_skills` | no (manifest:157, UNREACHABLE(P4)) | yes (manifest §4) | no | no (0) | keep |
| `list_tasks` | no (manifest:158, LATENT) | no | no | yes (972) | keep |
| `list_vision_items` | no (manifest:159, LATENT) | no | no | no (0) | candidate |
| `log_activity` | no (manifest:160, LATENT) | no | no | no (0) | candidate |
| `log_decision` | yes (manifest:161, USED) | no | yes (README.md:90; docs/install.md:117,124,125,128) | yes (1182) | keep |
| `mark_loop_resolved` | yes (manifest:162, USED) | no | no | no (0) | keep |
| `mark_next_action_done` | no (manifest:163, LATENT) | no | no | no (0) | candidate |
| `mark_procedural_used` | yes (manifest:164, USED) | no | no | no (0) | keep |
| `navigate_knowledge` | no (manifest:165, LATENT) | no | no | no (0) | candidate |
| `outline_knowledge` | no (manifest:166, DEAD-CANDIDATE) | no | no | no (0) | candidate |
| `promote_atom_to_knowledge` | no (manifest:167, LATENT) | no | no | no (0) | candidate |
| `promote_vision_to_task` | no (manifest:168, LATENT) | no | no | no (0) | candidate |
| `propose_behavior_rule` | no (manifest:169, LATENT) | no | no | no (0) | candidate |
| `propose_goal` | no (manifest:170, LATENT) | no | no | no (0) | candidate |
| `propose_project` | no (manifest:171, LATENT) | no | no | no (0) | candidate |
| `query_procedural` | yes (manifest:172, USED) | no | no | no (0) | keep |
| `recall` | yes (manifest:173, USED) | yes (plan:477,520) | yes (README.md:177) | no (0) | keep |
| `reconcile_dashboard` | yes (manifest:174, USED) | no | yes (docs/install.md:124) | no (0) | keep |
| `reconcile_merged_prs` | yes (manifest:175, USED) | no | no | no (0) | keep |
| `record_outcome` | no (manifest:176, LATENT) | no | no | yes (16) | keep |
| `resolve_handoff` | yes (manifest:177, USED) | no | yes (README.md:165; docs/install.md:125) | yes (8) | keep |
| `restore_project` | no (added after the manifest; see note 1) | no | no | no (0) | candidate |
| `search_atoms` | no (manifest:178, DEAD-CANDIDATE) | no | no | yes (4) | keep |
| `search_knowledge` | yes (manifest:179, USED) | no | no | yes (32) | keep |
| `search_skills` | no (manifest:180, UNREACHABLE(P4)) | yes (plan:596) | no | no (0) | keep |
| `set_session_handoff` | yes (manifest:181, USED) | no | yes (docs/install.md:124,126) | yes (180) | keep |
| `set_task_status` | no (manifest:182, LATENT) | no | no | yes (115) | keep |
| `start_work` | yes (manifest:183, USED) | no | yes (docs/install.md:124) | yes (1) | keep |
| `submit_review` | no (manifest:184, LATENT) | no | no | no (0) | candidate |
| `sync_repo` | yes (manifest:185, USED) | no | yes (README.md:165; docs/install.md:115,125) | no (0) | keep |
| `sync_to_notion` | no (manifest:186, LATENT) | no | yes (docs/install.md:293) | no (0) | keep |
| `system_health` | no (manifest:187, LATENT) | no | no | yes (3) | keep |
| `task_checklist_add_item` | no (manifest:188, LATENT) | no | no | yes (95) | keep |
| `task_checklist_complete` | no (manifest:189, DEAD-CANDIDATE) | no | no | yes (14) | keep |
| `task_checklist_toggle` | no (manifest:190, LATENT) | no | no | no (0) | candidate |
| `traverse_atoms` | no (manifest:191, LATENT) | no | no | no (0) | candidate |
| `update_goal` | no (added after the manifest; see note 1) | no | no | no (0) | candidate |
| `update_project` | no (manifest:192, LATENT) | no | no | no (0) | candidate |
| `update_project_status` | yes (manifest:193, USED) | no | yes (README.md:165; docs/install.md:125) | no (0) | keep |
| `update_skill_from_outcome` | no (manifest:194, UNREACHABLE(P4)) | yes (plan:597) | no | no (0) | keep |
| `update_task` | yes (manifest:195, USED) | no | yes (docs/install.md:124) | yes (2061) | keep |
| `update_vision_item` | no (manifest:196, LATENT) | no | no | no (0) | candidate |
| `upsert_project_arch` | yes (manifest:197, USED) | no | yes (README.md:165; docs/install.md:125) | yes (4) | keep |
| `use_skill` | no (manifest:198, UNREACHABLE(P4)) | yes (plan:596) | no | no (0) | keep |

## Candidates (39)

These have no signal in any column. Before proposing a removal, check the two groups that
the four columns cannot see:

- **Another tool points at it**: `task_checklist_toggle` (successor of the deprecated
  `task_checklist_complete`); `navigate_knowledge` (successor of the deprecated
  `outline_knowledge`); `restore_project` (the only undo for `delete_project`).
- **Not deployed yet when the calls were counted**: `update_goal`, `delete_goal`. Zero calls
  says nothing about them.

The other 34: `analyze_agent_behavior`, `analyze_recent_patterns`, `confirm_proposals`,
`create_concept`, `create_goal`, `delete_project`, `delete_task`,
`detect_completion_candidates`, `detect_unclosed_loops`, `evaluate_outcome`,
`find_failed_patterns`, `generate_reflection`, `get_latest_reflection`, `get_project`,
`get_upcoming_work`, `get_work_session_trace`, `list_active_repos`, `list_behavior_rules`,
`list_recent_outcomes`, `list_recent_work_sessions`, `list_reflections`, `list_vision_items`,
`log_activity`, `mark_next_action_done`, `outline_knowledge`, `promote_atom_to_knowledge`,
`promote_vision_to_task`, `propose_behavior_rule`, `propose_goal`, `propose_project`,
`submit_review`, `traverse_atoms`, `update_project`, `update_vision_item`.

`outline_knowledge` is the strongest of them: the manifest (§3) already proved it a duplicate.
