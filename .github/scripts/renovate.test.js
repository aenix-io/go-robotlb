// Every pinned toolchain version in the workflows and the Makefile has a
// Renovate manager that tracks it; otherwise it silently stays behind.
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
    for (const versionInput of trimmed.matchAll(/(?:^|[^A-Za-z0-9_$])([a-z][a-z0-9]*(?:[-_][a-z0-9]+)*[-_]version|version)\s*:\s*/g)) {
      const start = versionInput.index + versionInput[0].length;
      const remainder = trimmed.slice(start);
      const span = literalSpan(trimmed, start);
      const literal = span ? trimmed.slice(span[0], span[1]) : remainder;
      if (remainder.trim() && !literal.includes('$')) {
        found.push({
          file, line, previousLine, number: index + 1, kind: 'version input', name: versionInput[1],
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
      const before = trimmed.slice(0, nameStart);
      const rest = trimmed.slice(nameEnd);
      // A name directly after ${ or $( is a reference unless a default or an
      // assignment with a literal value follows it.
      let separator;
      if (before.endsWith('${')) {
        separator = /^:?[-=](?=[^}\s])/.exec(rest);
      } else if (before.endsWith('$(')) {
        separator = /^=(?=[^)\s])/.exec(rest);
      } else {
        separator = /^\s*(?:\?=|=|:)\s*/.exec(rest);
      }
      if (!separator && /\$[({]#?$/.test(before)) {
        continue;
      }
      const valueEnd = matchIndex + 1 < matches.length ? matches[matchIndex + 1].index : trimmed.length;
      const remainder = trimmed.slice(nameEnd, valueEnd);
      if (!remainder.trim()) {
        continue;
      }
      const span = separator ? literalSpan(trimmed, nameEnd + separator[0].length) : null;
      const literal = span ? trimmed.slice(span[0], span[1]) : remainder;
      if (literal.includes('$')) {
        continue;
      }
      let kind = separator?.[0].trim() === ':' ? 'env-block VERSION key' : 'run-step VERSION assignment';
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
  const files = workflowFiles();
  files.push({ file: 'Makefile', lines: fs.readFileSync(path.join(root, 'Makefile'), 'utf8').split('\n') });
  return files.flatMap(({ file, lines }) => versionPinsInLines(file, lines));
}

function trackedBy(file, line, datasource) {
  const pin = versionPinsInLines(file, [line])[0];
  if (!pin || pin.valueStart === null || pin.valueEnd === null) {
    return false;
  }
  return (config.customManagers || []).some((manager) =>
    manager.datasourceTemplate === datasource &&
    manager.managerFilePatterns.some((pattern) => filePattern(pattern).test(file)) &&
    manager.matchStrings.some((source) => [...line.matchAll(new RegExp(source, 'dg'))].some((match) => {
      if (!match.indices?.groups?.currentValue) {
        return false;
      }
      const [start, end] = match.indices.groups.currentValue;
      return start === pin.valueStart && end === pin.valueEnd;
    })));
}

function trackedPin(pin) {
  if (pin.valueStart === null || pin.valueEnd === null) {
    return false;
  }
  const input = `${pin.previousLine}\n${pin.line}`;
  const lineOffset = pin.previousLine.length + 1;
  return (config.customManagers || []).some((manager) =>
    manager.managerFilePatterns.some((pattern) => filePattern(pattern).test(pin.file)) &&
    manager.matchStrings.some((source) => [...input.matchAll(new RegExp(source, 'dg'))].some((match) => {
      if (!match.indices?.groups?.currentValue) {
        return false;
      }
      const [start, end] = match.indices.groups.currentValue;
      return start - lineOffset >= pin.valueStart && end - lineOffset <= pin.valueEnd;
    })));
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
      if (envVersionExemptions.has(pin.name)) {
        continue;
      }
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
    'GOBIN=$(CURDIR) go install example.com/tool@$(SETUP_ENVTEST_VERSION)',
    'echo "${KIND_VERSION}"',
    'custom KIND_VERSION "${KIND_VERSION}"',
    '# FOO_VERSION="v1.0.0"',
    'echo "$version: done"',
    "  foo.version: '1.0'",
    'OUT=$(KIND_VERSION="v0.20.0" kind version)',
    'kind_version="${KIND_VERSION:-v0.20.0}"',
    'echo "${KIND_VERSION#v}"',
    'test -n "${KIND_VERSION:?missing}"',
    'echo "${KIND_VERSION:-}"',
    'echo "${#KIND_VERSION}"',
    'tag := $(KIND_VERSION:v%=%)',
  ];
  const pins = versionPinsInLines('.github/workflows/synthetic.yaml', lines);
  const names = pins.map((pin) => pin.name);
  assert.deepEqual(names, ['K8S_VERSION', 'KIND_VERSION', 'SHELLCHECK_IMAGE', 'KIND_VERSION', 'K8S_VERSION', 'K8S_VERSION', 'KIND_VERSION', 'K8S_VERSION', 'version', 'version', 'KIND_VERSION', 'KIND_VERSION']);
  assert.ok(!trackedPin(pins.find((pin) => pin.name === 'K8S_VERSION' && pin.valueStart === null)));
});

test('named version inputs are tracked or fail closed', () => {
  const file = '.github/workflows/pr.yaml';
  const pins = versionPinsInLines(file, [
    "  go-version: '1.27.5'",
    "  python-version: '3.15.3'",
    '  # renovate: datasource=github-releases depName=nodejs/node',
    "  node-version: '20.0.0'",
    "  node-version: '20.0.0'",
    '  kubectl-version: v1.30.0',
    '  # renovate: datasource=github-releases depName=kubernetes/kubernetes',
    '  kubectl-version: v1.30.0',
    "with: { python-version: '3.15.3', version: '0.9.0' }",
    "  go-version: '1.26.0'",
    "  go-version: '1.27.5'",
    "  python-version: '3.14.0'",
    "  python-version: '3.15.3'",
    '  kubectl_version: v1.30.0',
    '  # renovate: datasource=github-releases depName=kubernetes/kubernetes',
    '  kubectl_version: v1.30.0',
    '  node-version: ${{ inputs.node-version }}',
  ]);
  assert.deepEqual(pins.map((pin) => pin.name), ['go-version', 'python-version', 'node-version', 'node-version', 'kubectl-version', 'kubectl-version', 'python-version', 'version', 'go-version', 'go-version', 'python-version', 'python-version', 'kubectl_version', 'kubectl_version']);
  assert.ok(trackedPin(pins[0]));
  assert.ok(trackedPin(pins[1]));
  assert.ok(trackedPin(pins[2]));
  assert.ok(!trackedPin(pins[3]));
  assert.ok(!trackedPin(pins[4]));
  assert.ok(trackedPin(pins[5]));
  assert.ok(trackedPin(pins[6]));
  assert.ok(!trackedPin(pins[7]));
  assert.ok(trackedPin(pins[8]));
  assert.ok(trackedPin(pins[9]));
  assert.ok(trackedPin(pins[10]));
  assert.ok(trackedPin(pins[11]));
  assert.ok(!trackedPin(pins[12]));
  assert.ok(trackedPin(pins[13]));
});

test('suffixed version keys never borrow Go or Python managers', () => {
  const pins = versionPinsInLines('.github/workflows/pr.yaml', [
    "  hugo-version: '0.120.0'",
    "  django-version: '5.1.0'",
    "  cpython-version: '3.12.0'",
  ]);
  assert.deepEqual(pins.map((pin) => pin.name), ['hugo-version', 'django-version', 'cpython-version']);
  assert.ok(!trackedPin(pins[0]));
  assert.ok(!trackedPin(pins[1]));
  assert.ok(!trackedPin(pins[2]));
});

test('trackedPin matches only the named pin on its own line', () => {
  const file = '.github/workflows/pr.yaml';
  const setupUvPins = versionPinsInLines(file, ["python-version: '3.15.3'", "version: '0.9.0'"]);
  assert.equal(setupUvPins.length, 2);
  assert.ok(trackedPin(setupUvPins.find((pin) => pin.name === 'python-version')));
  assert.ok(!trackedPin(setupUvPins.find((pin) => pin.name === 'version')));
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

test('Go and Python managers keep prerelease suffixes', () => {
  const file = '.github/workflows/pr.yaml';
  for (const [key, datasource, value] of [['go-version', 'golang-version', '1.27.0-rc.1'], ['python-version', 'python-version', '3.15.0-rc.1']]) {
    const line = `  ${key}: '${value}'`;
    assert.ok(trackedBy(file, line, datasource), `${key} must preserve the full ${value}`);
  }
});

test('every Makefile VERSION assignment is tracked or explicitly exempted', () => {
  const pins = toolVersionPins().filter((pin) => pin.file === 'Makefile');
  assert.ok(pins.length > 0, 'the Makefile contains VERSION assignments');
  for (const pin of pins) {
    if (envVersionExemptions.has(pin.name)) {
      continue;
    }
    assert.ok(trackedPin(pin), `unsupported or untracked pin: ${pin.file}:${pin.number}: ${pin.line.trim()}`);
  }
});

function k8sApiVersion() {
  const goMod = fs.readFileSync(path.join(root, 'go.mod'), 'utf8');
  const api = /^\s*k8s\.io\/api\s+v(0\.\d+\.\d+)\s*$/m.exec(goMod);
  assert.ok(api, 'go.mod must pin k8s.io/api');
  return api[1];
}

function envtestPins() {
  return toolVersionPins().filter((pin) => pin.name === 'ENVTEST_K8S_VERSION');
}

function pinValue(pin) {
  return pin.valueStart === null ? null : pin.line.slice(pin.valueStart, pin.valueEnd);
}

function envtestAdvice(apiVersion) {
  return `Bump ENVTEST_K8S_VERSION in pr.yaml and Makefile to a 1.${apiVersion.split('.')[1]}.x release shown by setup-envtest list`;
}

function envtestMinorErrors(pins, apiVersion) {
  const apiMinor = apiVersion.split('.')[1];
  return pins
    .filter((pin) => /^1\.(\d+)\.\d+$/.exec(pinValue(pin) ?? '')?.[1] !== apiMinor)
    .map((pin) => `${pin.file}:${pin.number}: ${pinValue(pin) ?? pin.line.trim()}. ${envtestAdvice(apiVersion)}`);
}

function envtestValueErrors(pins, apiVersion) {
  if (new Set(pins.map(pinValue)).size <= 1) {
    return [];
  }
  const values = pins.map((pin) => `${pin.file}:${pin.number}=${pinValue(pin)}`).join(', ');
  return [`ENVTEST_K8S_VERSION values differ (${values}). ${envtestAdvice(apiVersion)}`];
}

test('every ENVTEST_K8S_VERSION pin stays on the k8s.io/api minor', () => {
  const pins = envtestPins();
  for (const file of ['.github/workflows/pr.yaml', 'Makefile']) {
    assert.ok(pins.some((pin) => pin.file === file), `${file} must pin ENVTEST_K8S_VERSION`);
  }
  assert.deepEqual(envtestMinorErrors(pins, k8sApiVersion()), []);
});

test('every ENVTEST_K8S_VERSION pin has the same value', () => {
  assert.deepEqual(envtestValueErrors(envtestPins(), k8sApiVersion()), []);
});

test('ENVTEST_K8S_VERSION checks apply to pins outside pr.yaml and the Makefile', () => {
  const file = '.github/workflows/other.yaml';
  const wrongMinor = versionPinsInLines(file, ['  ENVTEST_K8S_VERSION="1.30.0"']);
  assert.equal(envtestMinorErrors(wrongMinor, '0.37.4').length, 1);
  const rightMinor = versionPinsInLines(file, ['  ENVTEST_K8S_VERSION="1.37.2"']);
  assert.deepEqual(envtestMinorErrors(rightMinor, '0.37.4'), []);
  const suffixed = versionPinsInLines(file, ['  ENVTEST_K8S_VERSION="1.37.0-rc.1"']);
  assert.equal(envtestMinorErrors(suffixed, '0.37.4').length, 1);
  const shellDefault = versionPinsInLines(file, ['  : "${ENVTEST_K8S_VERSION:-1.37.0}"']);
  assert.equal(pinValue(shellDefault[0]), '1.37.0');
  assert.deepEqual(envtestMinorErrors(shellDefault, '0.37.4'), []);
  const samePatch = versionPinsInLines(file, ['  ENVTEST_K8S_VERSION: "1.37.0"', '  ENVTEST_K8S_VERSION="1.37.0"']);
  assert.deepEqual(envtestValueErrors(samePatch, '0.37.4'), []);
  const otherPatch = versionPinsInLines(file, ['  ENVTEST_K8S_VERSION: "1.37.0"', '  ENVTEST_K8S_VERSION="1.37.2"']);
  assert.deepEqual(envtestMinorErrors(otherPatch, '0.37.4'), []);
  assert.equal(envtestValueErrors(otherPatch, '0.37.4').length, 1);
});
