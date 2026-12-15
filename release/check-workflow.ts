// Checks that a GitHub workflow file keeps the safety rules of the walkie gate.
//
// Usage:
//   bun walkie/release/check-workflow.ts <workflow file>
//   bun walkie/release/check-workflow.ts --public <workflow file>
//
// Without --public it checks the private repo's workflow. With it, the workflow of the public
// repo, where walkie is the repo root; the rules that differ are in "Two sets of rules" below.
// It prints why the file breaks a rule and exits 1, or prints nothing and exits 0.
// The file is read as YAML and the rules look at the parsed data, so a rule holds however
// the file is written. walkie/release/gate.test.sh calls this for the real workflow and for
// unsafe copies of it.

const manualOnly = "github.event_name == 'workflow_dispatch'";
const whilePublic = "${{ !github.event.repository.private }}";
// A tag or a branch can be moved to other code later. A full commit SHA cannot.
// A name is the owner, the repository, maybe a path inside it, then @ and the SHA. No part may
// be empty, "." or "..": such a part could point out of the owner that the rule below reads.
const namePart = String.raw`(?!\.\.?[/@])[A-Za-z0-9_.-]+`;
const pinnedAction = new RegExp(`^${namePart}(?:/${namePart})+@[0-9a-f]{40}$`);
// A SHA pins the code, not who wrote it. Only these owners are trusted to run in the gate.
const trustedOwners = ["actions", "oven-sh"];
// The keys each level may hold: the ones the workflow uses today. Any other key is refused,
// because many of them change what runs without breaking another rule here: a token for one
// job, a shell that runs nothing, a step that may fail, a job that waits for another one. A
// new key goes into its list in the same change that adds it to the workflow.
const knownKeys = {
  workflow: ["name", "on", "permissions", "jobs"],
  job: ["if", "runs-on", "timeout-minutes", "steps"],
  step: ["uses", "with", "run"],
  // What goes into an action. With "ref" a checkout would test another commit.
  with: ["go-version", "cache-dependency-path", "node-version"],
};

function refuse(why: string): never {
  console.log(why);
  process.exit(1);
}

function isMap(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// holdsNothing is true for a key written with no value, or with an empty map.
function holdsNothing(value: unknown): boolean {
  return value === null || (isMap(value) && Object.keys(value).length === 0);
}

function refuseUnknownKeys(where: string, map: Record<string, unknown>, known: string[]): void {
  const unknown = Object.keys(map).find((key) => !known.includes(key));
  if (unknown !== undefined) refuse(`${where} holds a key the check does not know: ${unknown}`);
}

function hasExactlyKeys(map: Record<string, unknown>, keys: string[]): boolean {
  const found = Object.keys(map).sort();
  return found.length === keys.length && [...keys].sort().every((key, i) => key === found[i]);
}

const args = process.argv.slice(2);
const isPublic = args[0] === "--public";
const path = isPublic ? args[1] : args[0];
if (!path || args.length !== (isPublic ? 2 : 1)) refuse("usage: bun check-workflow.ts [--public] <workflow file>");

// Two sets of rules. The private repo holds walkie in a folder, and GitHub counts its macOS
// minutes ten times, so macOS runs only by hand. The public repo has walkie as its root and
// pays nothing for macOS while it is public, so its macOS job runs whenever the repo is not
// private. It also has a job that checks commit subjects, which needs the whole history.
const rules = isPublic
  ? {
      // The commands a gate job runs, in this order: the test of the gate script, then the gate.
      gate: ["sh release/gate.test.sh", "release/gate.sh"],
      notUbuntuIf: whilePublic,
      jobs: ["commits", "linux", "macos"],
      withKeys: [...knownKeys.with, "fetch-depth"],
    }
  : {
      gate: ["sh walkie/release/gate.test.sh", "walkie/release/gate.sh"],
      notUbuntuIf: manualOnly,
      jobs: undefined,
      withKeys: knownKeys.with,
    };
// The one job of the public workflow that runs no gate: it checks the subject of each commit.
const lintCommands = ["sh release/lint-commits.sh"];
if (typeof Bun.YAML?.parse !== "function") refuse("this bun has no YAML parser, so the workflow cannot be checked; install a newer bun");
if (!(await Bun.file(path).exists())) refuse("the workflow file does not exist");

const text = await Bun.file(path).text();
// GitHub reads the file with another YAML reader, and the two do not agree on every
// character. A line break that only one of them knows can hide a key from this check. So
// the file may hold only plain ASCII text and line feeds, which both read the same way.
if (/[^\n\x20-\x7e]/.test(text)) refuse("the workflow file holds a character that is not plain ASCII text");
let workflow: unknown;
try {
  workflow = Bun.YAML.parse(text);
} catch {
  refuse("the workflow file is not YAML");
}
if (!isMap(workflow) || !isMap(workflow.jobs)) refuse("the file is not a workflow with jobs");
refuseUnknownKeys("the workflow", workflow, knownKeys.workflow);
if (rules.jobs && !hasExactlyKeys(workflow.jobs, rules.jobs)) {
  refuse(`the public workflow must have exactly the jobs ${rules.jobs.join(", ")}`);
}

// It runs for every push to main and every pull request, and can be started by hand. A
// filter under a trigger would stop the run for some changes, so none is allowed.
const on = workflow.on;
const triggersAreWhole =
  isMap(on) &&
  hasExactlyKeys(on, ["push", "pull_request", "workflow_dispatch"]) &&
  isMap(on.push) &&
  hasExactlyKeys(on.push, ["branches"]) &&
  Array.isArray(on.push.branches) &&
  on.push.branches.length === 1 &&
  on.push.branches[0] === "main" &&
  holdsNothing(on.pull_request) &&
  holdsNothing(on.workflow_dispatch);
if (!triggersAreWhole) refuse("a trigger is missing, or one has a filter");

// The token only reads the code. A job cannot set its own, wider one: the key is not known.
const token = workflow.permissions;
if (!isMap(token) || !hasExactlyKeys(token, ["contents"]) || token.contents !== "read") {
  refuse("the token is not read-only");
}

const actions: string[] = [];
let aLinuxJobRuns = false;
for (const [name, job] of Object.entries(workflow.jobs)) {
  if (!isMap(job)) refuse(`the job ${name} is not a job`);
  refuseUnknownKeys(`the job ${name}`, job, knownKeys.job);

  // Only a job on ubuntu may start by itself, and it has no condition at all. Any other
  // runner starts only on its condition: by hand in the private repo, while the repo is
  // public in the public one. That holds for macOS in any spelling, a list, or a matrix.
  const runner = job["runs-on"];
  const onUbuntu = typeof runner === "string" && runner.startsWith("ubuntu-");
  if (onUbuntu ? "if" in job : job.if !== rules.notUbuntuIf) {
    refuse("a job that is not on ubuntu can start by itself, or a Linux job can be skipped");
  }

  // A job with no list of steps runs no gate, so it stops here.
  if (!Array.isArray(job.steps)) refuse(`the job ${name} has no steps`);
  const runs: unknown[] = [];
  for (const step of job.steps) {
    if (!isMap(step)) refuse(`the job ${name} has a step that is not a step`);
    refuseUnknownKeys(`a step of the job ${name}`, step, knownKeys.step);
    if ("with" in step) {
      if (!isMap(step.with)) refuse(`a step of the job ${name} has a with that is not a map`);
      refuseUnknownKeys(`the with of a step of the job ${name}`, step.with, rules.withKeys);
    }
    if ("uses" in step) {
      if (typeof step.uses !== "string" || !pinnedAction.test(step.uses)) {
        refuse("an action is not pinned by a full commit SHA with its version");
      }
      if (!trustedOwners.includes(step.uses.split("/")[0])) {
        refuse("an action comes from an owner that is not trusted");
      }
      actions.push(step.uses);
      // In the public repo go.sum sits at meow/go.sum. Without the right path the Go cache
      // never matches, and every run downloads every module again.
      if (isPublic && step.uses.startsWith("actions/setup-go@")) {
        if (!isMap(step.with) || step.with["cache-dependency-path"] !== "meow/go.sum") {
          refuse(`the setup-go step of the job ${name} has no cache-dependency-path: meow/go.sum`);
        }
      }
    }
    if ("run" in step) runs.push(step.run);
  }

  // Every job runs the two gate commands and no other command. One more command could change
  // the gate script before it runs, and a job with one command less would still go green.
  // The commit check of the public repo runs its one command and nothing else.
  const lints = isPublic && name === "commits";
  const commands = lints ? lintCommands : rules.gate;
  if (runs.length !== commands.length || runs.some((run, at) => run !== commands[at])) {
    refuse(
      lints
        ? `the job ${name} does not run lint-commits.sh and nothing else`
        : `the job ${name} does not run gate.test.sh, then gate.sh, and nothing else`,
    );
  }
  if (onUbuntu && !lints) aLinuxJobRuns = true;
}
if (actions.length === 0) refuse("no step uses an action");
// A push must start a job. Only a job on ubuntu starts by itself.
if (!aLinuxJobRuns) refuse("no job runs on Linux, so a push would run no gate");

// A SHA says nothing to a reader, so each one has its version in a comment after it. YAML
// drops comments, so this one rule reads the text: every use of an action needs its own
// line "uses: <action>@<sha> # v<number>". The same text in another place does not count.
const lines = text.split("\n").map((line) => line.trim().replace(/^- +/, ""));
for (const action of new Set(actions)) {
  const start = `uses: ${action} # v`;
  const uses = actions.filter((other) => other === action).length;
  const withVersion = lines.filter((line) => line.startsWith(start) && /^[0-9]/.test(line.slice(start.length))).length;
  if (withVersion < uses) refuse("an action is not pinned by a full commit SHA with its version");
}
