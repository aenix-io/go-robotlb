// Every pinned toolchain version in the workflows has a Renovate manager
// that tracks it; otherwise it silently stays behind.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.join(__dirname, '..', '..');
const config = JSON.parse(fs.readFileSync(path.join(root, 'renovate.json'), 'utf8'));
// This version follows the k8s.io/* modules in go.mod, not a release feed.
const envVersionExemptions = new Set(['ENVTEST_K8S_VERSION']);

// managerFilePatterns holds "/regex/" strings.
function filePattern(pattern) {
  const match = pattern.match(/^\/(.*)\/$/);
  return new RegExp(match ? match[1] : pattern);
}

function workflowFiles() {
  const dir = path.join(root, '.github', 'workflows');
  return fs.readdirSync(dir).filter((f) => /\.ya?ml$/.test(f)).map((name) => {
    const file = `.github/workflows/${name}`;
    return { file, lines: fs.readFileSync(path.join(root, file), 'utf8').split('\n') };
  });
}

function workflowLines(key) {
  const found = [];
  for (const { file, lines } of workflowFiles()) {
    for (const line of lines) {
      if (line.trim().startsWith(`${key}:`)) {
        found.push({ file, line });
      }
    }
  }
  return found;
}

function literalSpan(text, start) {
  const quote = text[start];
  if (quote === '"' || quote === "'") {
    const end = text.indexOf(quote, start + 1);
    return end === -1 ? null : [start + 1, end];
  }
  const value = /^[^\s,}\]"']+/.exec(text.slice(start));
  return value ? [start, start + value[0].length] : null;
}

function versionPinsInLines(file, lines) {
  const found = [];
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    const trimmed = line.trim();
    const previousLine = lines[index - 1] || '';
    const contentOffset = line.length - line.trimStart().length;
    if (trimmed.startsWith('#')) {
      continue;
    }
    const versionInput = /(?:^|[^A-Za-z0-9_-])version\s*:\s*/.exec(trimmed);
    if (versionInput) {
      const start = versionInput.index + versionInput[0].length;
      const remainder = trimmed.slice(start);
      const span = literalSpan(trimmed, start);
      const literal = span ? trimmed.slice(span[0], span[1]) : remainder;
      if (remainder.trim() && !literal.includes('$')) {
        found.push({
          file, line, previousLine, number: index + 1, kind: 'version input', name: 'version',
          valueStart: span ? span[0] + contentOffset : null,
          valueEnd: span ? span[1] + contentOffset : null,
        });
      }
    }
    const matches = [...trimmed.matchAll(/(?:^|[^A-Za-z0-9_$.])([A-Z0-9_]+(?:VERSION|_IMAGE))(?![A-Za-z0-9_])/g)];
    for (let matchIndex = 0; matchIndex < matches.length; matchIndex++) {
      const match = matches[matchIndex];
      const name = match[1];
      const nameStart = match.index + match[0].length - name.length;
      const nameEnd = nameStart + name.length;
      if (/\$\{[^}]*$/.test(trimmed.slice(0, nameStart))) {
        continue;
      }
      const valueEnd = matchIndex + 1 < matches.length ? matches[matchIndex + 1].index : trimmed.length;
      const remainder = trimmed.slice(nameEnd, valueEnd);
      if (!remainder.trim()) {
        continue;
      }
      const separator = /^\s*(?:\?=|=|:)\s*/.exec(trimmed.slice(nameEnd));
      const span = separator ? literalSpan(trimmed, nameEnd + separator[0].length) : null;
      const literal = span ? trimmed.slice(span[0], span[1]) : remainder;
      if (literal.includes('$')) {
        continue;
      }
      let kind = /^\s*:/.test(trimmed.slice(nameEnd)) ? 'env-block VERSION key' : 'run-step VERSION assignment';
      if (name.endsWith('_IMAGE')) {
        kind = 'run-step IMAGE assignment';
      }
      found.push({
        file, line, previousLine, number: index + 1, kind, name,
        valueStart: span ? span[0] + contentOffset : null,
        valueEnd: span ? span[1] + contentOffset : null,
      });
    }
  }
  return found;
}

function toolVersionPins() {
  return workflowFiles().flatMap(({ file, lines }) => versionPinsInLines(file, lines));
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

function trackedPin(pin) {
  if (pin.valueStart === null || pin.valueEnd === null) {
    return false;
  }
  const input = `${pin.previousLine}\n${pin.line}`;
  const lineOffset = pin.previousLine.length + 1;
  return (config.customManagers || []).some((manager) =>
    manager.managerFilePatterns.some((pattern) => filePattern(pattern).test(pin.file)) &&
    manager.matchStrings.some((source) => {
      const match = new RegExp(source, 'd').exec(input);
      if (match === null || !match.indices?.groups?.currentValue) {
        return false;
      }
      const [start, end] = match.indices.groups.currentValue;
      return start - lineOffset >= pin.valueStart && end - lineOffset <= pin.valueEnd;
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

for (const kind of ['version input', 'run-step VERSION assignment', 'run-step IMAGE assignment']) {
  test(`every ${kind} has a matching Renovate comment and custom manager`, () => {
    const pins = toolVersionPins().filter((pin) => pin.kind === kind);
    assert.ok(pins.length > 0, `the workflows contain a ${kind}`);
    for (const pin of pins) {
      assert.ok(trackedPin(pin), `unsupported or untracked pin: ${pin.file}:${pin.number}: ${pin.line.trim()}`);
    }
  });
}

test('every env-block VERSION key is tracked or explicitly exempted', () => {
  const pins = toolVersionPins().filter((pin) => pin.kind === 'env-block VERSION key');
  assert.ok(pins.length > 0, 'the workflows contain an env-block VERSION key');
  for (const pin of pins) {
    if (envVersionExemptions.has(pin.name)) {
      continue;
    }
    assert.ok(trackedPin(pin), `unsupported or untracked pin: ${pin.file}:${pin.number}: ${pin.line.trim()}`);
  }
});

test('custom managers accept digits in version and image variable names', () => {
  const file = '.github/workflows/pr.yaml';
  const versionPin = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=kubernetes/kubernetes', '  K8S_VERSION="v1.37.0"'])[0];
  assert.ok(trackedPin(versionPin));
  const imagePin = versionPinsInLines(file, ['# renovate: datasource=docker depName=koalaman/shellcheck', '  SHELLCHECK_V2_IMAGE="koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d"'])[0];
  assert.ok(trackedPin(imagePin));
  const makePin = versionPinsInLines('Makefile', ['# renovate: datasource=github-releases depName=kubernetes/kubernetes', 'K8S_VERSION ?= v1.37.0'])[0];
  assert.ok(trackedPin(makePin));
});

test('scanner finds version and image pins by variable name', () => {
  const lines = [
    'export K8S_VERSION="v1.37.0"',
    'readonly KIND_VERSION="v0.33.0"',
    'echo "SHELLCHECK_IMAGE=koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d" >> "$GITHUB_ENV"',
    'env: { KIND_VERSION: v0.33.0 }',
    '- run: K8S_VERSION="v1.37.0"',
    'K8S_VERSION="v1.37.0" KIND_VERSION="v0.33.0"',
    'K8S_VERSION="${K8S_VERSION}"',
    'VERSION=pr-${{ github.event.pull_request.number }}',
    '# renovate: datasource=github-releases depName=kubernetes/kubernetes',
    'custom K8S_VERSION "v1.37.0"',
    '{ version: "v1.0.0" }',
    'version: ${{ inputs.version }}',
    'go install "example.com/tool@${K8S_VERSION}"',
    'echo "${KIND_VERSION}"',
    'custom KIND_VERSION "${KIND_VERSION}"',
    '# FOO_VERSION="v1.0.0"',
  ];
  const pins = versionPinsInLines('.github/workflows/synthetic.yaml', lines);
  const names = pins.map((pin) => pin.name);
  assert.deepEqual(names, ['K8S_VERSION', 'KIND_VERSION', 'SHELLCHECK_IMAGE', 'KIND_VERSION', 'K8S_VERSION', 'K8S_VERSION', 'KIND_VERSION', 'K8S_VERSION', 'version']);
  assert.ok(!trackedPin(pins.find((pin) => pin.name === 'K8S_VERSION' && pin.valueStart === null)));
});

test('trackedPin matches only the named pin on its own line', () => {
  const file = '.github/workflows/pr.yaml';
  const setupUv = versionPinsInLines(file, ["python-version: '3.15.3'", "version: '0.9.0'"])[0];
  assert.ok(!trackedPin(setupUv));
  const singleQuoted = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=golangci/golangci-lint', "  version: 'v2.15.0'"])[0];
  assert.ok(trackedPin(singleQuoted));
  const doubleQuoted = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=golangci/golangci-lint', '  version: "v2.15.0"'])[0];
  assert.ok(!trackedPin(doubleQuoted));
  const overrun = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=golangci/golangci-lint', '  version: v2.15.0"'])[0];
  assert.ok(!trackedPin(overrun));
  const substringPins = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=kubernetes/kubernetes', 'ENVTEST_K8S_VERSION="1.37.0" K8S_VERSION="1.37.0"']);
  assert.equal(substringPins.length, 2);
  assert.ok(!trackedPin(substringPins.find((pin) => pin.name === 'K8S_VERSION')));
  const plainComment = versionPinsInLines(file, ['# plain comment', 'FOO_VERSION="v1"'])[0];
  assert.ok(!trackedPin(plainComment));
  const multiplePins = versionPinsInLines(file, ['# renovate: datasource=github-releases depName=kubernetes/kubernetes', 'K8S_VERSION="v1.37.0" KIND_VERSION="v0.33.0"']);
  assert.equal(multiplePins.length, 2);
  assert.ok(!trackedPin(multiplePins.find((pin) => pin.name === 'KIND_VERSION')));
  assert.ok(trackedPin(multiplePins.find((pin) => pin.name === 'K8S_VERSION')));
});
