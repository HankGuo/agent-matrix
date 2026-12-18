"use strict";
const {test} = require("node:test");
const assert = require("node:assert/strict");
const {spawnSync} = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const {fixture} = require("./locked-fixture.cjs");
const cli = path.join(__dirname, "../review-cohort.cjs");

for (const [expected, code, options] of [
  ["PASS", 0, {openInference:true}],
  ["REGRESSION", 2, {regression:true}],
  ["INCONCLUSIVE", 3, {omit:true}],
  ["INCONCLUSIVE", 3, {openInference:true,dualConflict:true}],
]) {
  test("transaction-free CLI emits " + expected + " with exit " + code, t => {
    const directory = fs.mkdtempSync(path.join(os.tmpdir(), "locked-gate-"));
    t.after(() => fs.rmSync(directory, {recursive:true,force:true}));
    const {pin, files} = fixture(options);
    const args = files.map((bytes, i) => {
      const filename = path.join(directory, i + ".json");
      fs.writeFileSync(filename, bytes, {mode:0o600});
      return filename;
    });
    const child = spawnSync(process.execPath, [cli,"--locked",pin,...args], {encoding:"utf8"});
    assert.equal(child.status, code, child.stderr);
    assert.equal(JSON.parse(child.stdout).status, expected);
    assert.doesNotMatch(child.stdout + child.stderr, /locked-gate-|example-private|traceId/);
    if (code === 3) {
      fs.unlinkSync(args[4]);
      const missing = spawnSync(process.execPath, [cli,"--locked",pin,...args], {encoding:"utf8"});
      assert.equal(missing.status, 3);
      assert.equal(JSON.parse(missing.stdout).status, "INCONCLUSIVE");
    }
  });
}

test("GitHub adapter defaults to shadow, then blocks a regression when switched to enforce", t => {
  const directory = fs.mkdtempSync(path.join(os.tmpdir(), "locked-action-"));
  t.after(() => fs.rmSync(directory, {recursive:true,force:true}));
  const {pin, files} = fixture({regression:true});
  const args = files.map((bytes,i) => {
    const name = path.join(directory, "private member " + i + ".json");
    fs.writeFileSync(name,bytes,{mode:0o600});
    return name;
  });
  const output = path.join(directory,"output");
  const vars = {
    RUNNER_TEMP:directory, GITHUB_ACTION_PATH:path.join(__dirname,".."), GITHUB_OUTPUT:output,
    MATRIX_PIN:pin, MATRIX_SUITE:args[0], MATRIX_BASELINE_OTLP:args[1], MATRIX_BASELINE_OBSERVATIONS:args[2],
    MATRIX_CANDIDATE_OTLP:args[3], MATRIX_CANDIDATE_OBSERVATIONS:args[4],
  };
  for (const [enforce, code] of [["false",0],["true",2]]) {
    fs.writeFileSync(output,"");
    const shell = path.join(__dirname,"../scripts/github-release-gate.sh");
    const result = spawnSync("bash",[shell],{env:{...process.env,...vars,MATRIX_ENFORCE:enforce}, encoding:"utf8"});
    assert.equal(result.status,code,result.stderr);
    const [status,file] = fs.readFileSync(output,"utf8").trim().split("\n");
    assert.equal(status,"status=REGRESSION");
    assert.equal(JSON.parse(fs.readFileSync(file.slice("report=".length),"utf8")).status,"REGRESSION");
    assert.doesNotMatch(result.stdout + result.stderr, /private member/);
  }
});
