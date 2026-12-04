## MODIFIED Requirements

### Requirement: Refusal checks
A refusal SHALL put a check in the list only where it tells the reader something, and SHALL carry the full refusal reason as its summary. When a plan is refused before its check exists: a plan waiting on another pull request's Lock SHALL get a `queued` check titled `locked by PR #N, re-plan once it's released`, or `locked by another pull request, re-plan once it's released` when the holder cannot be read; a plan refused because `turnip.yaml` sets an override the Server does not permit (see the `runner-access` capability) SHALL get a check completed as `failure` titled `runner.serviceAccount is not permitted` or `clone.submodules is not permitted`; a plan refused because turnip could not take the Lock SHALL get a check completed as `failure` titled `lock could not be acquired`; a plan refused because the base branch could not be read (see the `checkout` capability) SHALL get a check completed as `failure` titled `base branch could not be read`. A refused mutating Operation, an Operation of either kind refused because another Operation is running for its Project (see the `locking` capability), and any refusal not listed here (for example arguments on a mutating command, or no usable recorded plan), SHALL create no check. The "already running" refusal in particular SHALL create none: on the same commit, a check of the same name would hide the running Operation's own, since GitHub shows the most recent check run of a name. A check that already exists when the Operation is refused SHALL be completed as `failure`, never moved back to queued, titled `operation could not be recorded` when the Operation Record could not be saved, `Runner Job could not be built` when the Job spec could not be assembled, `Runner Job could not be created` when Kubernetes refused the Job, or `operation could not be started` otherwise. A re-plan after a queued check SHALL create a new check under the same name; turnip SHALL NOT complete the queued one.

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
- **THEN** no check is created for `web`'s plan on the new head commit, and the comment's row reads the refusal reason

#### Scenario: A plan commented while another runs on the same commit
- **WHEN** a collaborator comments `/turnip diff web` while a plan for `web` runs on the same commit
- **THEN** no second `turnip/diff/web` check is created, so the pull request keeps showing the running plan's check, and that check completes when the plan does
