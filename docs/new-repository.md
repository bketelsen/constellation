# Repository settings

[Back to the README](../README.md).

## Gate prerequisites

On a checkout of this repository, `make verify` runs the template gate, checks
that the generated Go and TypeScript code matches the schemas, and runs
`go vet`, `go test`, `tsc` and the TypeScript tests. It needs Node.js 22 or
later, `make`, the Go toolchain pinned in `mise.toml`, and the npm packages
installed with `npm ci --ignore-scripts`. `mise install` provisions the pinned
Node.js and Go versions.

## GitHub settings

The gate, risk-path list and PR triage caller live in files in this repository.
Four settings for `bketelsen/constellation` live in GitHub instead and a
repository admin applies them.

1. **Labels.** The repository has the 5 labels PR triage uses: `risk:high` and
   `level:L1` to `level:L4`. Without `risk:high` the triage job fails. Without a
   level label it runs, writes a warning to the job summary and adds no level
   label. To create them on a fork or after deleting one:

   ```sh
   gh label create risk:high --repo bketelsen/constellation --color B60205 --description "Touches a path in .github/risk-paths.json"
   gh label create level:L1 --repo bketelsen/constellation --color B60205 --description "Read every line"
   gh label create level:L2 --repo bketelsen/constellation --color D93F0B --description "Read the diff"
   gh label create level:L3 --repo bketelsen/constellation --color FBCA04 --description "Skim"
   gh label create level:L4 --repo bketelsen/constellation --color 0E8A16 --description "Title and CI"
   ```

2. **Default-branch ruleset.** Not applied yet. It requires the `verify` check
   and a pull request for every change, and blocks deletion and force-push.
   Repository admins can bypass it. A repository admin applies it with:

   ```sh
   gh api -X POST repos/bketelsen/constellation/rulesets --input - <<'EOF'
   {"name":"main: require verify","target":"branch","enforcement":"active",
    "conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},
    "bypass_actors":[{"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"}],
    "rules":[{"type":"deletion"},{"type":"non_fast_forward"},
     {"type":"pull_request","parameters":{"required_approving_review_count":0,"dismiss_stale_reviews_on_push":false,
      "require_code_owner_review":false,"require_last_push_approval":false,"required_review_thread_resolution":false}},
     {"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,
      "do_not_enforce_on_create":false,"required_status_checks":[{"context":"verify","integration_id":15368}]}}]}
   EOF
   ```

   `15368` is the GitHub Actions app; `actor_id` 5 is the repository admin role.

3. **Private vulnerability reporting.** Not enabled yet. Enable it as a
   repository admin so the report link in [`SECURITY.md`](../SECURITY.md) works:

   ```sh
   gh api -X PUT repos/bketelsen/constellation/private-vulnerability-reporting
   ```

4. **Risk paths.** [`risk-paths.json`](../.github/risk-paths.json) lists this
   repository's high-risk paths at schema version 2: every glob has a level from
   `L1` to `L4` and a `why` that names its category, and `default_level` is set.
   Only L1 and L2 add `risk:high`. Use the categories, and the grading rule from
   version 1 to version 2, of the
   [core risk-path specification](https://github.com/frostyard/core/blob/main/docs/specs/risk-paths.md).
