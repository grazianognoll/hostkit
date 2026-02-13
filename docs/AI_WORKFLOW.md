# AI-Assisted Development Workflow

This project is built primarily with AI pair-programming.  
The goal is fast delivery with strict safety around auth, infrastructure, and privileged operations.

## 1) Core Rules

- Keep changes small and vertical (one feature slice per PR).
- Prefer test-first prompts: define expected behavior before generating code.
- Require human review for security-sensitive code and privileged operations.
- Never merge code that changes infra behavior without integration testing.
- Keep `SPEC.md`, `ROADMAP.md`, and `TASKS.md` in sync.

## 2) Standard Delivery Loop

1. **Pick a task** from `TASKS.md` (single scope).
2. **Write a mini-spec** (inputs, outputs, constraints, edge cases).
3. **Ask AI to implement** code + tests for that mini-spec.
4. **Run checks** locally (`lint`, unit tests, integration tests as applicable).
5. **Human review**:
   - correctness
   - security
   - infra impact
6. **Fix review feedback** with AI.
7. **Update docs** and mark task status.
8. **Merge** when all gates pass.

## 3) Mini-Spec Template (Use in Prompts)

Use this format when asking AI to implement a task:

```md
Task:
Context:
In scope:
Out of scope:
Inputs:
Outputs:
Validation rules:
Error cases:
Security constraints:
Acceptance checks:
Files to edit:
Tests to add:
```

## 4) Prompting Guidelines

- Be explicit about constraints (tenant isolation, idempotency, audit logs).
- Ask for minimal diffs, not broad refactors.
- Ask AI to reference exact files and endpoints.
- Ask AI to include tests for happy path + negative path.
- If behavior is ambiguous, resolve the decision before coding.

## 5) Review Checklist (Required)

For each PR:

- [ ] Scope matches one task/slice
- [ ] Tests cover success + failure paths
- [ ] Tenant isolation enforced in queries and handlers
- [ ] Mutating actions produce job + audit entries
- [ ] No direct privileged shell access from web API
- [ ] Agent uses strict allowlisted actions only
- [ ] Docs updated where behavior changed

## 6) Security Escalation Rules

Any change touching these areas requires explicit human approval before merge:

- Authentication/session/MFA
- RBAC/tenant authorization
- Privileged agent actions
- File rendering/writes under `/srv/clients` or mail configs
- Domain routing/redeploy logic

## 7) Testing Strategy by Change Type

- **UI-only**: component tests + smoke flow
- **API business logic**: unit + integration tests
- **Infra mutation**: integration tests + rollback/error-path tests
- **Security-sensitive**: add at least one abuse-case test

## 8) Definition of Done

A task is done only when:

- Code is merged
- Tests pass in CI
- Audit/job behavior is verified for mutating endpoints
- `TASKS.md` status is updated
- Relevant docs are updated

## 9) Anti-Patterns to Avoid

- Large AI-generated PRs with mixed concerns
- Missing negative-path tests
- Silent fallbacks in infrastructure operations
- Hidden behavior changes without spec/task updates
- “Temporary” security shortcuts in auth/agent code

