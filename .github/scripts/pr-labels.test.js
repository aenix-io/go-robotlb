// pr-labels.test.js — unit tests for pr-labels.js.
//
// Runs under stdlib `node --test`; no third-party test framework so the
// CI step doesn't have to install npm deps.

'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');

const {
  applyLabels,
  parseTitle,
  shouldCountForSize,
  countLines,
  sizeLabel,
  deriveLabels,
  labelsToRemove,
} = require('./pr-labels.js');

test('parseTitle: feat with controller scope', () => {
  assert.deepEqual(parseTitle('feat(controller): release on class change'), {
    kind: 'kind/feature',
    area: 'area/controller',
  });
});

test('parseTitle: fix with hetzner scope', () => {
  assert.deepEqual(parseTitle('fix(hetzner): retry locked balancers'), {
    kind: 'kind/bug',
    area: 'area/hetzner',
  });
});

test('parseTitle: ci type emits area/ci with no kind', () => {
  assert.deepEqual(parseTitle('ci(scripts): pin shellcheck'), {
    kind: null,
    area: 'area/ci',
  });
});

test('parseTitle: multi-scope takes the first scope that maps', () => {
  assert.equal(parseTitle('feat(unknown,config): add flag').area, 'area/config');
});

test('parseTitle: autocorrected type casing still maps', () => {
  assert.equal(parseTitle('Fix(controller): x').kind, 'kind/bug');
});

test('parseTitle: Revert "feat(helm): ..." preserves original kind+area', () => {
  assert.deepEqual(parseTitle('Revert "feat(helm): add probes"'), {
    kind: 'kind/feature',
    area: 'area/helm',
  });
});

test('parseTitle: a title that is not a conventional commit is uncategorized', () => {
  assert.deepEqual(parseTitle('Update README'), {
    kind: null,
    area: 'area/uncategorized',
  });
});

test('parseTitle: an unmapped scope falls back by type, then to uncategorized', () => {
  assert.equal(parseTitle('docs(weird): x').area, 'area/docs');
  assert.equal(parseTitle('feat(weird): x').area, 'area/uncategorized');
});

test('parseTitle: logging, memo and targets map to area/controller, fakehcloud to area/testing', () => {
  assert.equal(parseTitle('fix(logging): x').area, 'area/controller');
  assert.equal(parseTitle('refactor(memo): x').area, 'area/controller');
  assert.equal(parseTitle('feat(targets): x').area, 'area/controller');
  assert.equal(parseTitle('fix(fakehcloud): x').area, 'area/testing');
});

test('parseTitle: hack maps to area/testing, renovate to area/dependencies', () => {
  assert.equal(parseTitle('fix(hack): x').area, 'area/testing');
  assert.equal(parseTitle('chore(renovate): x').area, 'area/dependencies');
});

test('parseTitle: build has no kind and falls back to area/ci', () => {
  assert.deepEqual(parseTitle('build(make): x'), { kind: null, area: 'area/ci' });
  assert.equal(parseTitle('build(renovate): x').area, 'area/dependencies');
});

test('shouldCountForSize: go.sum and images do not count', () => {
  assert.equal(shouldCountForSize('go.sum'), false);
  assert.equal(shouldCountForSize('docs/diagram.svg'), false);
  assert.equal(shouldCountForSize('internal/config/config.go'), true);
});

test('countLines: sums additions and deletions of counted files', () => {
  assert.equal(countLines([
    { filename: 'internal/config/config.go', additions: 7, deletions: 3 },
    { filename: 'go.sum', additions: 500, deletions: 500 },
  ]), 10);
  assert.equal(countLines(undefined), 0);
});

test('sizeLabel: bucket boundaries', () => {
  // Mirrors .github/labels.yml: XS 0-9, S 10-29, M 30-99, L 100-499, XL 500-999, XXL 1000+
  assert.equal(sizeLabel(0), 'size/XS');
  assert.equal(sizeLabel(9), 'size/XS');
  assert.equal(sizeLabel(10), 'size/S');
  assert.equal(sizeLabel(29), 'size/S');
  assert.equal(sizeLabel(30), 'size/M');
  assert.equal(sizeLabel(99), 'size/M');
  assert.equal(sizeLabel(100), 'size/L');
  assert.equal(sizeLabel(499), 'size/L');
  assert.equal(sizeLabel(500), 'size/XL');
  assert.equal(sizeLabel(999), 'size/XL');
  assert.equal(sizeLabel(1000), 'size/XXL');
});

test('deriveLabels: kind, area and size in that order', () => {
  const files = [{ filename: 'internal/hetzner/hetzner.go', additions: 50, deletions: 10 }];
  assert.deepEqual(
    deriveLabels('feat(hetzner): adopt unlabelled balancers', files),
    ['kind/feature', 'area/hetzner', 'size/M'],
  );
});

test('deriveLabels: area/uncategorized is added while the PR carries no size label', () => {
  assert.deepEqual(
    deriveLabels('feat(unknown): x', [], ['do-not-merge/hold']),
    ['kind/feature', 'area/uncategorized', 'size/XS'],
  );
});

test('deriveLabels: area/uncategorized removed by a human is not restored once the PR has a size label', () => {
  assert.deepEqual(
    deriveLabels('feat(unknown): x', [], ['area/docs', 'size/XS']),
    ['kind/feature', 'size/XS'],
  );
});

test('deriveLabels: a real area is added on every run', () => {
  assert.deepEqual(
    deriveLabels('feat(controller): x', [], ['size/XS']),
    ['kind/feature', 'area/controller', 'size/XS'],
  );
});

test('a later run neither sends nor removes area/uncategorized the PR still carries', () => {
  // addLabels appends to the PR's labels, so sending it again would restore
  // one a human removed after the labels were read.
  const current = ['area/uncategorized', 'size/XS'];
  const derived = deriveLabels('feat(unknown): x', [], current);
  assert.deepEqual(derived, ['kind/feature', 'size/XS']);
  assert.deepEqual(labelsToRemove(current, derived), []);
});

const pr = { owner: 'o', repo: 'r', issueNumber: 7, title: 'fix(controller): x', files: [] };

// stubGitHub returns a client that serves current as the PR's labels and
// records each write; addLabels and removeLabel run the given hooks. Every
// request must address the issue of pr.
function stubGitHub(current, { addLabels = async () => {}, removeLabel = async () => {} } = {}) {
  const calls = [];
  const addressed = (params) => assert.deepEqual(
    { owner: params.owner, repo: params.repo, issue_number: params.issue_number },
    { owner: pr.owner, repo: pr.repo, issue_number: pr.issueNumber },
  );
  const github = {
    paginate: async (method, params) => {
      assert.equal(method, github.rest.issues.listLabelsOnIssue);
      addressed(params);
      return current.map((name) => ({ name }));
    },
    rest: {
      issues: {
        listLabelsOnIssue: () => {},
        addLabels: async (params) => {
          addressed(params);
          calls.push(`add ${params.labels.join(',')}`);
          await addLabels(params);
          calls.push('added');
        },
        removeLabel: async (params) => {
          addressed(params);
          calls.push(`remove ${params.name}`);
          await removeLabel(params);
        },
      },
    },
  };
  return { github, calls };
}

test('applyLabels: a failed add leaves the current labels in place and logs what it tried', async () => {
  const { github, calls } = stubGitHub(['area/uncategorized', 'size/M'], {
    addLabels: async () => { throw new Error('add failed'); },
  });
  const logged = [];

  await assert.rejects(applyLabels(github, pr, (line) => logged.push(line)), /add failed/);
  assert.deepEqual(calls, ['add kind/bug,area/controller,size/XS']);
  assert.deepEqual(logged, [
    'Derived labels: kind/bug, area/controller, size/XS',
    'Stale labels: area/uncategorized, size/M',
  ]);
});

test('applyLabels: stale labels are removed only after the add succeeds', async () => {
  const { github, calls } = stubGitHub(['area/uncategorized', 'size/M'], {
    addLabels: () => new Promise((resolve) => setImmediate(resolve)),
  });

  assert.deepEqual(await applyLabels(github, pr), {
    labels: ['kind/bug', 'area/controller', 'size/XS'],
    stale: ['area/uncategorized', 'size/M'],
  });
  assert.deepEqual(calls, [
    'add kind/bug,area/controller,size/XS',
    'added',
    'remove area/uncategorized',
    'remove size/M',
  ]);
});

test('applyLabels: a stale label already gone is skipped, another remove error fails the run', async () => {
  const gone = stubGitHub(['area/uncategorized', 'size/M'], {
    removeLabel: async ({ name }) => {
      if (name === 'area/uncategorized') throw Object.assign(new Error('gone'), { status: 404 });
    },
  });
  await applyLabels(gone.github, pr);
  assert.ok(gone.calls.includes('remove size/M'), 'the stale labels after a 404 are still removed');

  const broken = stubGitHub(['size/M'], { removeLabel: async () => { throw Object.assign(new Error('boom'), { status: 500 }); } });
  await assert.rejects(applyLabels(broken.github, pr), /boom/);
});

test('applyLabels: a PR that already has a size label and no area does not get area/uncategorized', async () => {
  const { github, calls } = stubGitHub(['size/XS']);

  await applyLabels(github, { ...pr, title: 'feat(unknown): x' });
  assert.deepEqual(calls, ['add kind/feature,size/XS', 'added']);
});

test('labelsToRemove: a size label other than the derived one is removed', () => {
  assert.deepEqual(
    labelsToRemove(['size/M', 'size/L', 'size/XL'], ['kind/bug', 'area/controller', 'size/XL']),
    ['size/M', 'size/L'],
  );
});

test('labelsToRemove: the derived size label stays', () => {
  assert.deepEqual(labelsToRemove(['size/XL'], ['kind/bug', 'area/controller', 'size/XL']), []);
});

test('labelsToRemove: area/uncategorized is removed once the title maps to a real area', () => {
  assert.deepEqual(
    labelsToRemove(['area/uncategorized', 'area/controller'], ['kind/feature', 'area/controller', 'size/L']),
    ['area/uncategorized'],
  );
});

test('labelsToRemove: area/uncategorized stays while the title maps to no area', () => {
  assert.deepEqual(labelsToRemove(['area/uncategorized'], ['area/uncategorized', 'size/S']), []);
  assert.deepEqual(labelsToRemove(['area/uncategorized'], ['kind/feature', 'size/S']), []);
});

test('labelsToRemove: a manual area, kind or unrelated label is never removed', () => {
  assert.deepEqual(
    labelsToRemove(
      ['area/docs', 'kind/regression', 'do-not-merge/hold', 'lgtm'],
      ['kind/bug', 'area/hetzner', 'size/XS'],
    ),
    [],
  );
});

test('TYPE_TO_KIND non-null values must all exist in .github/labels.yml', () => {
  // Drift pin: if TYPE_TO_KIND gains a value not in labels.yml, the
  // autolabeler creates a label on the fly (GitHub auto-creates),
  // which then survives the next labels-sync cron but is undocumented.
  const fs = require('node:fs');
  const path = require('node:path');
  const yaml = fs.readFileSync(path.join(__dirname, '..', 'labels.yml'), 'utf8');
  const declaredKinds = new Set(
    (yaml.match(/^- name: kind\/[a-z-]+/gm) || []).map((l) => l.replace(/^- name: /, '')),
  );

  const { TYPE_TO_KIND } = require('./pr-labels.js');
  for (const kindLabel of Object.values(TYPE_TO_KIND)) {
    if (kindLabel === null) continue;
    assert.ok(
      declaredKinds.has(kindLabel),
      `TYPE_TO_KIND emits ${kindLabel}, but .github/labels.yml does not declare it`,
    );
  }
});

test('SCOPE_TO_AREA and TYPE_FALLBACK_AREA values must all exist in .github/labels.yml', () => {
  const fs = require('node:fs');
  const path = require('node:path');
  const yaml = fs.readFileSync(path.join(__dirname, '..', 'labels.yml'), 'utf8');
  const declaredAreas = new Set(
    (yaml.match(/^- name: area\/[a-z-]+/gm) || []).map((l) => l.replace(/^- name: /, '')),
  );

  const { SCOPE_TO_AREA, TYPE_FALLBACK_AREA } = require('./pr-labels.js');
  const allAreaValues = new Set([
    ...Object.values(SCOPE_TO_AREA),
    ...Object.values(TYPE_FALLBACK_AREA),
    'area/uncategorized',
  ]);
  for (const areaLabel of allAreaValues) {
    assert.ok(
      declaredAreas.has(areaLabel),
      `SCOPE_TO_AREA / TYPE_FALLBACK_AREA emit ${areaLabel}, but .github/labels.yml does not declare it`,
    );
  }
});

test('SIZE_BUCKETS must match .github/labels.yml entries one-for-one', () => {
  // Pins the YAML-vs-JS correspondence. Drift between the labeller's
  // bucket list and the labels declared in .github/labels.yml would
  // silently produce labels that label-sync deletes on the next run.
  const fs = require('node:fs');
  const path = require('node:path');

  const yamlPath = path.join(__dirname, '..', 'labels.yml');
  const yaml = fs.readFileSync(yamlPath, 'utf8');

  // Parse the size/ section out by regex -- avoids a YAML dep.
  // Pattern: lines like `- name: size/XS`.
  const yamlSizeLabels = (yaml.match(/^- name: size\/\w+/gm) || [])
    .map((line) => line.replace(/^- name: /, ''));

  const { SIZE_BUCKETS } = require('./pr-labels.js');
  const jsBucketLabels = SIZE_BUCKETS.map((b) => b.label);

  // Each JS bucket must have a matching YAML entry; each YAML entry
  // must be present in the JS bucket list. Symmetric set equality.
  assert.deepEqual(
    new Set(jsBucketLabels),
    new Set(yamlSizeLabels),
    `JS SIZE_BUCKETS (${jsBucketLabels.join(',')}) must match .github/labels.yml size/* entries (${yamlSizeLabels.join(',')})`,
  );
});
