// Every pinned toolchain version in the workflows has a Renovate manager
// that tracks it; otherwise it silently stays behind.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, '..', '..');
const config = JSON.parse(fs.readFileSync(path.join(root, 'renovate.json'), 'utf8'));

// managerFilePatterns holds "/regex/" strings.
function filePattern(pattern) {
  const match = pattern.match(/^\/(.*)\/$/);
  return new RegExp(match ? match[1] : pattern);
}

function workflowLines(key) {
  const dir = path.join(root, '.github', 'workflows');
  const found = [];
  for (const name of fs.readdirSync(dir).filter((f) => /\.ya?ml$/.test(f))) {
    const file = `.github/workflows/${name}`;
    for (const line of fs.readFileSync(path.join(root, file), 'utf8').split('\n')) {
      if (line.trim().startsWith(`${key}:`)) {
        found.push({ file, line });
      }
    }
  }
  return found;
}

function trackedBy(file, line, datasource) {
  return (config.customManagers || []).some((manager) =>
    manager.datasourceTemplate === datasource &&
    manager.managerFilePatterns.some((pattern) => filePattern(pattern).test(file)) &&
    manager.matchStrings.some((source) => {
      const match = new RegExp(source).exec(line);
      return match !== null && /^\d+(\.\d+)*$/.test(match.groups.currentValue);
    }));
}

for (const [key, datasource] of [['python-version', 'python-version'], ['go-version', 'golang-version']]) {
  test(`every ${key} in the workflows is tracked through the ${datasource} datasource`, () => {
    const lines = workflowLines(key);
    assert.ok(lines.length > 0, `the workflows set ${key} somewhere`);
    for (const { file, line } of lines) {
      assert.ok(trackedBy(file, line, datasource), `${file}: ${line.trim()}`);
    }
  });
}
