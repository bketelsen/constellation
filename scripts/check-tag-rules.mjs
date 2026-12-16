// Fails unless GitHub keeps the tags v* from everybody but the role admin. That ruleset is the
// only thing that does: a tag runs the release workflow of its own commit (ADR-0027).
import { execFileSync } from 'node:child_process';

const rulesets = 'repos/bketelsen/constellation/rulesets';
const ask = (path) => JSON.parse(execFileSync('gh', ['api', path], { encoding: 'utf8' }));
const admin = 5; // GitHub's number for this role

const keeps = ({ conditions, rules, bypass_actors: who }) => {
  const { include, exclude } = conditions.ref_name;
  return (include.includes('refs/tags/v*') || include.includes('~ALL')) && exclude.length === 0
    && ['creation', 'update', 'deletion'].every((type) => rules.some((rule) => rule.type === type))
    // GitHub leaves this list out for who may not change the ruleset.
    && who?.length === 1 && who[0].actor_type === 'RepositoryRole' && who[0].actor_id === admin;
};

const active = ask(`${rulesets}?per_page=100`).filter((r) => r.target === 'tag' && r.enforcement === 'active');
if (!active.some(({ id }) => keeps(ask(`${rulesets}/${id}`)))) {
  console.error('GitHub has no active ruleset that lets only the role admin create, update and delete the tags v*: see ADR-0027');
  process.exit(1);
}
