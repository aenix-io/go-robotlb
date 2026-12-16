// pr-labels.js — Conventional-Commit-title-driven label derivation for PRs.
//
// Consumed by .github/workflows/pr-labels.yaml's actions/github-script
// step AND by pr-labels.test.js. The mapping functions are pure;
// applyLabels is the only one that calls the GitHub API, through the
// client it is handed, so the tests drive it with a stub.
//
// Design intent:
//   - kind/area/size labels are auto-applied on PR open/synchronize.
//   - applyLabels removes only the stale labels labelsToRemove picks.
//   - Conventional Commits title format is the single source of truth for
//     kind + area. Diff stats are the source of truth for size.

'use strict';

// Conventional Commit type → kind/* label.
// Some types intentionally map to NO kind (`null`) because the matching
// area covers them: `test` → area/testing (testing is an area, not a kind),
// `ci` and `build` → area/ci. Leaving kind null means addLabels won't
// fight an already-applied manual kind/* label.
const TYPE_TO_KIND = Object.freeze({
  fix: 'kind/bug',
  feat: 'kind/feature',
  docs: 'kind/documentation',
  test: null,
  chore: 'kind/cleanup',
  refactor: 'kind/cleanup',
  ci: null,
  build: null,
  perf: 'kind/cleanup',
});

// Conventional Commit scope → area/* label.
// Must match the area/* set declared in .github/labels.yml; unmatched
// scopes fall through to area/uncategorized, which is the explicit
// fallback declared there.
const SCOPE_TO_AREA = Object.freeze({
  controller: 'area/controller',
  logging: 'area/controller',
  memo: 'area/controller',
  targets: 'area/controller',
  hetzner: 'area/hetzner',
  naming: 'area/hetzner',
  ratelimit: 'area/hetzner',
  config: 'area/config',
  annotations: 'area/config',
  helm: 'area/helm',
  chart: 'area/helm',
  ci: 'area/ci',
  // ci-adjacent scope aliases -- a title like `ci(labels):` or
  // `ci(scripts):` is plumbing for the CI/automation surface, so
  // collapse them onto area/ci. Without this the autolabeler
  // misclassifies its OWN PR as area/uncategorized.
  labels: 'area/ci',
  scripts: 'area/ci',
  workflows: 'area/ci',
  workflow: 'area/ci',
  docs: 'area/docs',
  e2e: 'area/testing',
  fakehcloud: 'area/testing',
  hack: 'area/testing',
  envtest: 'area/testing',
  test: 'area/testing',
  testing: 'area/testing',
  deps: 'area/dependencies',
  dependencies: 'area/dependencies',
  renovate: 'area/dependencies',
});

// type → area fallback for cases where the scope is missing or
// unmapped but the type itself implies the area (`ci: foo` is plumbing,
// `test: foo` is testing infra, `docs: foo` is docs). Used only when
// SCOPE_TO_AREA didn't match -- explicit scope still wins.
const TYPE_FALLBACK_AREA = Object.freeze({
  ci: 'area/ci',
  build: 'area/ci',
  test: 'area/testing',
  docs: 'area/docs',
});

// File paths excluded from size counting: go.sum churns on every
// dependency bump, and binary diffs are not meaningful "lines changed".
const SIZE_EXCLUDE_PATTERNS = Object.freeze([
  /\.svg$/,
  /\.png$/,
  /^go\.sum$/,
]);

// Size bucket thresholds mirror .github/labels.yml exactly.
const SIZE_BUCKETS = Object.freeze([
  { max: 9, label: 'size/XS' },
  { max: 29, label: 'size/S' },
  { max: 99, label: 'size/M' },
  { max: 499, label: 'size/L' },
  { max: 999, label: 'size/XL' },
  { max: Infinity, label: 'size/XXL' },
]);

// Title regex: type(scope)!: subject. Scope and `!` are optional. The
// breaking-change `!` is recognised but does NOT alter the label set —
// breaking-change semantics belong on the maintainer side.
const TITLE_RE = /^(?<type>[a-z]+)(?:\((?<scope>[^)]+)\))?!?:\s+/;

// GitHub's "Revert" button produces titles of the form `Revert "<orig>"`.
// Parse the inner title so the original kind/area is preserved -- a
// revert PR otherwise lands as area/uncategorized with no kind, which
// loses the routing signal for triage.
const REVERT_RE = /^Revert\s+"(.+)"\s*$/;

/**
 * Parse a Conventional Commit title and return derived kind/area labels.
 * @param {string} title
 * @returns {{kind: string|null, area: string}} A title that maps to no
 *   area gets area/uncategorized.
 */
function parseTitle(title) {
  const trimmed = (title || '').trim();
  const revertMatch = trimmed.match(REVERT_RE);
  const target = revertMatch ? revertMatch[1] : trimmed;

  // Lowercase the type token before regex match so common autocorrect
  // forms like `Fix:` / `Feat(controller):` don't silently degrade to
  // kind:null + area/uncategorized. Scope is lowercased separately.
  // Only lowercase up to the first `:` to keep the body case-preserving
  // (not that we use it, but defensive).
  const colonIdx = target.indexOf(':');
  const head = colonIdx >= 0 ? target.slice(0, colonIdx).toLowerCase() : target.toLowerCase();
  const tail = colonIdx >= 0 ? target.slice(colonIdx) : '';
  const normalised = head + tail;

  const match = normalised.match(TITLE_RE);

  if (!match) {
    return { kind: null, area: 'area/uncategorized' };
  }

  const type = match.groups.type;
  // Multi-scope split: `feat(hetzner,config):` and `feat(controller/watch):`
  // are common; try each component left-to-right and take the first
  // that matches SCOPE_TO_AREA. If none match, fall through to the
  // type-fallback / uncategorized chain.
  const rawScope = (match.groups.scope || '').trim().toLowerCase();
  const scopeParts = rawScope ? rawScope.split(/[,/]/).map((s) => s.trim()).filter(Boolean) : [];

  const kind = TYPE_TO_KIND[type] ?? null;

  let area;
  for (const part of scopeParts) {
    if (SCOPE_TO_AREA[part]) {
      area = SCOPE_TO_AREA[part];
      break;
    }
  }
  if (!area) {
    area = TYPE_FALLBACK_AREA[type] || 'area/uncategorized';
  }

  return { kind, area };
}

/**
 * Decide whether a file path counts toward the size bucket.
 * @param {string} path
 * @returns {boolean}
 */
function shouldCountForSize(path) {
  return !SIZE_EXCLUDE_PATTERNS.some((re) => re.test(path));
}

/**
 * Sum added + deleted lines across files, ignoring excluded paths.
 * @param {Array<{filename: string, additions: number, deletions: number}>} files
 * @returns {number}
 */
function countLines(files) {
  return (files || [])
    .filter((f) => shouldCountForSize(f.filename))
    .reduce((sum, f) => sum + (f.additions || 0) + (f.deletions || 0), 0);
}

/**
 * Map a line count to the matching size/* label.
 * @param {number} lines
 * @returns {string}
 */
function sizeLabel(lines) {
  const bucket = SIZE_BUCKETS.find((b) => lines <= b.max);
  return bucket.label;
}

/**
 * Compose the labels to add to a PR. area/uncategorized is added only while
 * the PR carries no size/* label, that is until the labeller first completes
 * on it, so removing it later sticks while a size/* label stays on the PR.
 * @param {string} title
 * @param {Array} files
 * @param {string[]} [currentLabels=[]] label names on the PR
 * @returns {string[]} Deduplicated. Order: kind (if present), area (if
 *   added), size.
 *   Today's mapping can't collide across kind/area/size namespaces, but
 *   the dedup is explicit so a future taxonomy reshuffle (e.g. moving
 *   `area/testing` into a `kind/test` shape) doesn't double-list a
 *   label and then trigger a spurious GitHub API error or audit-log
 *   noise.
 */
function deriveLabels(title, files, currentLabels = []) {
  const { kind, area } = parseTitle(title);
  const size = sizeLabel(countLines(files));
  const completedBefore = currentLabels.some((name) => name.startsWith('size/'));

  const labels = [];
  if (kind) labels.push(kind);
  if (area !== 'area/uncategorized' || !completedBefore) labels.push(area);
  labels.push(size);

  return [...new Set(labels)];
}

/**
 * Pick the stale labels among those the PR carries.
 * @param {string[]} current label names on the PR
 * @param {string[]} derived output of deriveLabels
 * @returns {string[]} Every size/* other than the derived one, and
 *   area/uncategorized once the derived area is a real one; no other label.
 */
function labelsToRemove(current, derived) {
  const keep = new Set(derived);
  const realArea = derived.some((name) => name.startsWith('area/') && name !== 'area/uncategorized');
  return current.filter((name) => !keep.has(name)
    && (name.startsWith('size/') || (name === 'area/uncategorized' && realArea)));
}

/**
 * Apply the derived labels to a PR through github, the client
 * actions/github-script provides, and remove the stale ones.
 * @param {object} github
 * @param {{owner: string, repo: string, issueNumber: number, title: string, files: Array}} pr
 * @param {(line: string) => void} [log] gets both label sets before any write
 * @returns {Promise<{labels: string[], stale: string[]}>}
 */
async function applyLabels(github, { owner, repo, issueNumber, title, files }, log = () => {}) {
  const issue = { owner, repo, issue_number: issueNumber };
  // Read the labels from the API, not the event payload: a run for an
  // earlier event may have added one after this event fired.
  const current = await github.paginate(github.rest.issues.listLabelsOnIssue, { ...issue, per_page: 100 });
  const currentNames = current.map((label) => label.name);
  const labels = deriveLabels(title, files, currentNames);
  const stale = labelsToRemove(currentNames, labels);
  log(`Derived labels: ${labels.join(', ')}`);
  log(`Stale labels: ${stale.join(', ') || 'none'}`);

  // A failed add must leave the current size and area labels intact.
  await github.rest.issues.addLabels({ ...issue, labels });

  for (const name of stale) {
    try {
      await github.rest.issues.removeLabel({ ...issue, name });
    } catch (error) {
      // 404: the label is already gone from the PR.
      if (error.status !== 404) throw error;
    }
  }

  return { labels, stale };
}

module.exports = {
  applyLabels,
  parseTitle,
  shouldCountForSize,
  countLines,
  sizeLabel,
  deriveLabels,
  labelsToRemove,
  // Exposed for direct test assertion on the contents of the constants.
  TYPE_TO_KIND,
  SCOPE_TO_AREA,
  TYPE_FALLBACK_AREA,
  SIZE_BUCKETS,
};
