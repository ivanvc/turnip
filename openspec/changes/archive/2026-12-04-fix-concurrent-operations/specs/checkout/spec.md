## RENAMED Requirements

- FROM: `### Requirement: Head commit with the base branch merged in`
- TO: `### Requirement: The commit checked out, with the base branch merged in`

## MODIFIED Requirements

### Requirement: The commit checked out, with the base branch merged in
The clone SHALL check out one commit of the pull request and merge one commit of its base branch into it. For a plan, these SHALL be the pull request's head commit and the base branch's tip, both as of dispatch. For a mutating command, they SHALL be the two its plan used, as recorded with the plan (see the `locking` capability), never the pull request's current head or the base branch's current tip, even when either has moved since the plan. The clone SHALL fetch, from the pull request's repository URL, both commits, each to a depth of 50 commits, check out the pull request's commit, and merge the base branch commit into it with a non-fast-forward merge commit (message `turnip-merge`, author `turnip <turnip@localhost>`). The tool SHALL run against the result of that merge, so a plan sees what merging the pull request would produce at that moment, and a mutating command runs against exactly what its plan ran against. When no base branch is given, the clone SHALL check out the pull request's commit alone. A recorded commit that can no longer be fetched SHALL fail the checkout (see "Checkout failures are reported, not retried"). The Server SHALL resolve the base branch's tip when it dispatches a plan; when it cannot read it, the plan SHALL be refused before its Lock is taken, as turnip's own failure, with the reason `reading base branch <branch>: <error>` (its check is the `project-checks` capability's).

If the merge fails because the two shallow histories share no commit within the fetched depth (git's `refusing to merge unrelated histories`), the clone SHALL fetch the full history once (`git fetch --unshallow`) and retry the merge once.

#### Scenario: A pull request behind its base branch
- **WHEN** a pull request's base branch has gained a commit since the branch was created
- **THEN** the tool runs against the checked-out commit with that base commit merged in

#### Scenario: A branch older than the fetch depth
- **WHEN** the checked-out commit and the base branch tip have no common ancestor within 50 commits of each
- **THEN** the clone fetches the full history and retries the merge, and the Operation proceeds if that merge succeeds

#### Scenario: A plan checks out the head
- **WHEN** a plan for `web` is dispatched while the pull request's head is commit B and the base branch's tip is commit M
- **THEN** the clone checks out commit B and merges commit M into it

#### Scenario: A mutating command after a push
- **WHEN** `web`'s plan ran at commit A, a push has since made commit B the head, and `/turnip apply web` is dispatched
- **THEN** the clone checks out commit A, not commit B, and merges into it the base branch commit that the plan at commit A merged

#### Scenario: The base branch moved since the plan
- **WHEN** `web`'s plan merged base branch commit M1, the base branch's tip has since moved to commit M2, and `/turnip apply web` is dispatched
- **THEN** the clone merges M1, not M2, so the apply runs against what its plan ran against

#### Scenario: A recorded base commit that can no longer be fetched
- **WHEN** the base branch was force-pushed after the plan, and the base commit the plan merged can no longer be fetched
- **THEN** the checkout fails with a message beginning `clone failed: `, and the apply does not run

#### Scenario: The base branch cannot be read
- **WHEN** reading the base branch `main` from GitHub fails while a plan for `web` is dispatched
- **THEN** no Lock is taken and no Runner Job is created, and `web`'s row reads `reading base branch main: <error>`
