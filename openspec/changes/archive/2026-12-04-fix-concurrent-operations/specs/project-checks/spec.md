## MODIFIED Requirements

### Requirement: Check name and lifecycle
For each Operation it dispatches, turnip SHALL create a check run on the commit the Operation runs at (the pull request's head commit for a plan, and the commit its plan ran at for a mutating command; see the `locking` capability), named `turnip/<operation>/<project>` (for example `turnip/diff/web`), operation first. It SHALL be created `in_progress` before the Runner Job, with the summary ``Running `<operation>` for project `<project>`.``, and completed with conclusion `success` or `failure` when the Operation finishes. A check SHALL carry no details text, at creation or completion: the Operation's output is in the results comment (see the `pr-comment` capability), so a check's completion never depends on the output's size. Each new Operation SHALL create a new check run under the same name; an older run is never reused. Titles SHALL be plain text with parts joined by commas, and SHALL never repeat the status the icon already shows.

#### Scenario: Plan runs and completes
- **WHEN** an automatic plan dispatches `diff` for Project `web`
- **THEN** a check `turnip/diff/web` appears in progress, titled `running`
- **AND** when the Runner reports success it is completed as `success`, titled with its count text, with no details text

#### Scenario: A plan with very large output
- **WHEN** a plan's output is 160,406 characters, more than GitHub accepts as a check's text
- **THEN** its check is completed as usual, since no output is sent with it, and the output appears in the results comment

#### Scenario: An apply of an earlier commit's plan
- **WHEN** `/turnip apply web` runs the plan made at commit A while the pull request's head is commit B
- **THEN** its check `turnip/apply/web` is created on commit A, and commit B's checks are unchanged

### Requirement: Refusal checks
A refusal SHALL put a check in the list only where it tells the reader something, and SHALL carry the full refusal reason as its summary. When a plan is refused before its check exists: a plan waiting on another pull request's Lock SHALL get a `queued` check titled `locked by PR #N, re-plan once it's released`, or `locked by another pull request, re-plan once it's released` when the holder cannot be read; a plan refused because another Operation is running for the Project (see the `locking` capability) SHALL get a `queued` check titled `<operation> running, re-plan once it finishes`; a plan refused because `turnip.yaml` sets an override the Server does not permit (see the `runner-access` capability) SHALL get a check completed as `failure` titled `runner.serviceAccount is not permitted` or `clone.submodules is not permitted`; a plan refused because turnip could not take the Lock SHALL get a check completed as `failure` titled `lock could not be acquired`; a plan refused because the base branch could not be read (see the `checkout` capability) SHALL get a check completed as `failure` titled `base branch could not be read`. A refused mutating Operation, and any refusal not listed here (for example arguments on a mutating command, or no usable recorded plan), SHALL create no check. A check that already exists when the Operation is refused SHALL be completed as `failure`, never moved back to queued, titled `operation could not be recorded` when the Operation Record could not be saved, `Runner Job could not be built` when the Job spec could not be assembled, `Runner Job could not be created` when Kubernetes refused the Job, or `operation could not be started` otherwise. A re-plan after a queued check SHALL create a new check under the same name; turnip SHALL NOT complete the queued one.

#### Scenario: Plan waits on another pull request
- **WHEN** a plan for `web` is refused because pull request #5 holds its Lock
- **THEN** a check `turnip/diff/web` is created `queued`, titled `locked by PR #5, re-plan once it's released`

#### Scenario: Override not permitted
- **WHEN** a plan is refused because the Project sets `runner.serviceAccount` and the Server does not permit it
- **THEN** a check is created completed as `failure`, titled `runner.serviceAccount is not permitted`, its summary naming the setting to add to `TURNIP_ALLOWED_OVERRIDES`

#### Scenario: Kubernetes refuses the Job
- **WHEN** the check for an Operation is in progress and Kubernetes rejects its Runner Job
- **THEN** the check is completed as `failure` titled `Runner Job could not be created`

#### Scenario: Refused apply
- **WHEN** `/turnip apply web` is refused because no plan is recorded
- **THEN** no check run is created for it

#### Scenario: The base branch cannot be read
- **WHEN** a plan for `web` is refused because the base branch could not be read
- **THEN** a check `turnip/diff/web` is created completed as `failure`, titled `base branch could not be read`

#### Scenario: Plan refused while an apply runs
- **WHEN** a push's automatic plan for `web` is refused because this pull request's apply for `web` is running
- **THEN** a check `turnip/diff/web` is created `queued` on the new head commit, titled `apply running, re-plan once it finishes`
