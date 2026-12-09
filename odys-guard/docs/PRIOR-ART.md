# ODYS Guard prior art and position

Status: design, checkpoint (a). Guard is a design; no implementation exists yet, and the present tense
about Guard means "is designed to". Every statement about Guard in this document describes what the
design documents (DESIGN.md, API.md, POLICY.md, SECURITY.md) specify, not software that has been run.
Statements about other projects describe what those projects publish about themselves.

Contents

1. [Status and method](#1-status-and-method)
2. [Summary](#2-summary)
3. [Comparison table](#3-comparison-table)
4. [The eight projects](#4-the-eight-projects)
5. [The wider landscape](#5-the-wider-landscape)
6. [Position](#6-position)
7. [Ideas adopted from prior art](#7-ideas-adopted-from-prior-art)
8. [Sources](#8-sources)

---

## 1. Status and method

The survey was done on 2026-12-08. It covers eight projects: agentgateway, kube-handrail,
Kubernetes-MCP-Guard, kytral-guard, mcp-guardrail-proxy, mcp-firewall, AEGIS and hoop.dev. Three of those
names are shared by several projects (AEGIS, mcp-guardrail-proxy, mcp-firewall). Section 4 says which
project each section is about and names the others.

What was read: each project's README, documentation, changelog and, where noted, source files, fetched as
raw files from its repository; package registry records (crates.io, npm, PyPI); and for Aegis the source
of its paper, which is kept in its repository. Section 8 lists the files.

What was not done, and what could not be checked:

- Nothing was installed or run. A statement here means "the project's own material says this".
- For kube-handrail, Kubernetes-MCP-Guard and kytral-guard the reading was documentation, contracts,
  decision records, changelogs, test READMEs and manifests. Their implementation source was not read.
- Repository web pages were not reachable from the research environment, so stars, issue counts and
  recent activity are not reported for any project. Maturity is described from version fields, changelog
  and registry dates, and the projects' own words.
- Directory listings were not available. "Not found in the documents read" means not found in the files
  listed in section 8, including keyword searches of them. It never means the project lacks the feature.
- Some listed files were read in part (opening lines, named sections, or a keyword search); section 8
  does not mark which.

Confidence labels. No label: read in the project's own README, documentation, manifest or source file.
"(secondary source)": from a search-result snippet or a third-party page; the primary page was not read.
"(not verified)": could not be checked, or is our inference from what was read; inferences say so. Where
we noticed that a project's documents disagree on a point reported here, the section says so and does not
pick a side.

## 2. Summary

kube-handrail is the closest prior art. It already has most of the mechanisms in Guard's design: typed
plan and apply actions, credentials held by the guard and not by the agent, approvals bound to a hash of
the arguments, single use, expiry, an approver who is never the requester, budgets, a cooldown, a flapping
rule, change freezes, kill switches, a check after the change with a bounded automatic revert, and an
admission policy that bounds its own writer identity. Guard's design does not present any of those
mechanisms as new. kube-handrail runs on AWS services for Amazon EKS and requires a human approval for
every write.

Across the eight, several things are common. Approvals bound to the exact request and usable once appear
in kube-handrail, Kubernetes-MCP-Guard, kytral-guard, ressl/mcp-firewall and hoop, and Aegis issues a
signed receipt over an argument hash. A hash-chained log appears in Kubernetes-MCP-Guard, kytral-guard,
ressl/mcp-firewall and Aegis. Five of the eight sit in front of an executor that keeps its own credentials
(for agentgateway this is our inference, not verified); kube-handrail and Kubernetes-MCP-Guard, and hoop
in some of its modes, hold the Kubernetes credential themselves. We did not find, in the documents read
for any of the eight, a check that an action is warranted by the current state of its target.

Section 6 states the position. What Guard's design adds is narrow: a model-checked and
conformance-checked kernel (a TLA+ model checked with TLC within small bounds, and a checker that replays
the audit log against rules of which most are named after the model's invariants; a model, not a proof of the code), an
automatic tier gated on evidence and live preconditions, a before-and-after
outcome verdict with compensation, a red-team scorecard that lists known misses, admission policies aimed
at identities other than Guard with a STOP at the API server, and cloud-neutral packaging. The same
section says what the design does not claim and where the others are ahead of v0.1. The others have
published code; Guard has documents.

## 3. Comparison table

One column per project, using the primary match for each shared name. Cells summarise section 4. "Not
found" means not found in the documents read (section 1). The last column is a design, not a product.

| | agentgateway | kube-handrail | Kubernetes-MCP-Guard | kytral-guard | mcp-guardrail-proxy (bostonaholic) | mcp-firewall (ressl) | AEGIS (Justin0504/Aegis) | hoop.dev | Guard (design, not built) |
|---|---|---|---|---|---|---|---|---|---|
| Where it sits; who holds the Kubernetes credentials | Network proxy for MCP, A2A, LLM and HTTP traffic. Holds credentials for its MCP backends; the Kubernetes credential stays with the MCP server behind it (our inference, not verified) | MCP tools on AWS Lambda behind Bedrock AgentCore Gateway. The guard holds them (reader and writer EKS access entries) | HTTP MCP gateway in front of a private MCP server. The guard holds a kubeconfig | On the agent's machine, as the agent's OS user (hooks, stdio MCP proxy, SDK). The agent keeps them | stdio proxy in front of one MCP server. Holds none; the upstream keeps its own | stdio proxy around an MCP server, plus an SDK mode. Holds none; the upstream inherits the environment | Decision gateway called by an SDK inside the agent; MCP and LLM proxies. The agent keeps them | Protocol-aware reverse proxy (Sidecar) and an access Gateway. Either hoop holds the credential or the caller keeps its own, by mode | Executor of typed actions. Guard's ServiceAccount holds the write credentials; agents hold a Guard token |
| Typed Kubernetes actions | No: tool name plus JSON arguments | Yes: four (scale, restart, rollback, adjust HPA) as plan and apply pairs; no manifests | Three typed operations, plus apply and delete of Deployment, Service and ConfigMap manifests | No: free-form commands, analysed; default allow | No: regex over tool names and argument strings | No: tool patterns and argument globs | No: tool names and argument strings | No: HTTP method, path and headers of Kubernetes API traffic | Nine (seven mutating, two reads); no manifests, no free-form commands; the `guard kubectl` CLI maps a fixed set of verbs onto the typed actions |
| Human approval: bound to what, single use, expiry, self-approval | Not found (standalone configuration schema searched) | Every write. SHA-256 of action and arguments, plus object pins. Single use. Plan 300 s, approval valid 120 s. Approver must differ from requester; machine identities never approve | Every mutation. Intent digest and review digest. One successful execution. Challenge 15 min by default. Default policy: approver must be the same human as the requester, in a separate browser session | `confirm` decisions. Request id and arguments hash. Once. 60 s by default. Approver identity is declared, not verified | The decision type exists; no approver ships, calls stay pending; the request does not carry the arguments | Terminal or loopback dashboard. SHA-256 over session, call, tool, agent and canonical arguments. Consumed once. 1 to 300 s, default 60. No requester identity beyond a client label (our inference, not verified) | Pending check, auto-block after 10 min. An allow yields a signed receipt over tool, argument hash and agent; replay checking is left to the verifier. Approver authorization (not verified) | Sidecar: the exact statement, byte for byte. One run. Time limits optional, default none. Approver groups, minimum approvals, distinct approvers | Approval-tier actions, and by default a scale that lowers the replica count. Action id, action hash and pins. Consumed in the start record. Mandatory TTL. The kernel refuses an approver equal to the requester, and any agent principal |
| Rate limits, budgets, cooldowns | Request rate limits (token bucket, per client and tool). LLM budgets in USD or tokens. No cooldown found | Budgets per object, agent and globally; cooldown; flapping rule; blast-radius step; freezes; kill switches | Not found (replica bound 0 to 5) | None; a machine-wide kill switch | None | Rate limits (global, per rule, per agent); kill switch | USD budgets; per-tenant rate limit; kill switch after N violations | MCP lane: per-session call budget and per-tool calls per minute | Four token buckets (action, target, requester, global); cooldowns; blast radius; freezes; STOP |
| Checks at execution time | Request data, identity and CEL rules; no reading of the target's live state found | Policy, kill switch and freeze re-checked; uid, generation, replicas and GitOps markers re-read; server-side dry run. PDB headroom is an approver warning that never blocks | Eight gates: grant, validity window, both digests recomputed, second server-side dry run, live drift | None; static analysis before the call | Policy and session taint, per call | Its pipeline, per call; no target state | None found against target state; its evidence concerns where the instruction came from | Rules per statement; no target state found | Full re-evaluation at commit on a fresh snapshot: pins, health, rollout, PDB headroom (`delete_pod` and scale down), HPA, GitOps ownership, evidence consistency (freshness is judged once, at submit) |
| Outcome verification and compensation | Outcome recorded in metrics and logs; not verified | One reading after the window. Revert for scale and HPA changes, if the human approved it with the plan, at most once | Not found | None | None; it does not read tool results | None; opt-in workspace snapshots | The SDK reports the result. Reversibility classes and rollback sagas | Reads the upstream's status; no verification of resulting state found | Baseline at commit, sampling, verdict on two consecutive samples. Compensation for scale, rollback and cordon, at most once |
| Audit integrity | Access logs, traces, metrics; no tamper-evidence claim found | Write-once S3 objects (Object Lock) written by a separate identity; no hash chain, by its own statement | Hash chain per component stream in PostgreSQL, in the transaction of the state change; no external sink yet | HMAC-keyed chain and a signed tail marker | JSONL written before the forward; a failed write denies; no chain | SHA-256 chain; optional Ed25519 signature per entry | Hash-chained traces; Merkle transparency log with signed roots and witnesses; signed receipts | JSON-lines events written before the forward; no chain claim found | SHA-256 chain with no key, fsync before effect; a record that grants or consumes something takes effect only once its head is in an in-cluster ConfigMap anchor; the head is also published outside; the log is also the state |
| Formal methods | Not found | Not found | Not found | Not found | Nine TLA+ specs checked with TLC; a broken variant per spec; state graphs walked by Rust tests | Not found | None claimed | Not found | TLA+ model checked with TLC; mutants; log-replay conformance checker |
| Adversarial tests | Fuzz targets | Adversarial cases inside its integration and end-to-end suites; no scorecard | Safety E2E suite for seven properties (opt-in); unit tests of injection guardrails | Bypass regressions, command corpora, known limits kept as `todo` tests | 11-scenario replay corpus; known misses listed in the README | Pattern-based injection detector; 373 tests including adversarial protocol cases | AgentDojo, adaptive attacker and rug-pull harnesses; results published with their cost | Differential lexer tests against PostgreSQL's parser; split-read matrix | Attack corpus as data, run in CI; scorecard with a known-misses section |
| Bypass resistance | Network placement (our inference, not verified); no admission component found | Minimal RBAC; a ValidatingAdmissionPolicy that bounds its own writer identity; plan-time check of that policy; drift sentinel | Namespace-scoped RBAC; no admission policy found | Not claimed: "a control layer, not a sandbox" | Not addressed in the files read | Not claimed against a process under the operator's OS account | Stated non-goal for an agent that skips the SDK; receipts for executors that verify them | Placement and credential custody; no admission component found | Credential custody; RBAC limited to the verbs the actions need; admission policies against other identities in labelled namespaces (installed observing; they reject once set to `[Deny]`); STOP at the API server, whose binding is always `[Deny]` |

## 4. The eight projects

Each section ends with what Guard's design takes from the project or shares with it (**Takes**), where
Guard's design differs (**Differs**), and where the project is ahead of Guard's v0.1 design (**Ahead**).

### 4.1 agentgateway

**What it is.** A Linux Foundation project, by its README (donated by Solo.io (secondary source)).
Apache-2.0. A Rust data plane with a Go Kubernetes controller. Version 1.8.1 was released on 2026-12-01;
the README says "currently in active development". In its own words: "an open source proxy built on
AI-native protocols (MCP & A2A) that provides drop-in security, observability, and governance for
agent-to-LLM, agent-to-tool, and agent-to-agent communication".

**What matters here.** It is a general gateway and does not claim to be a Kubernetes action guard. Policy
is CEL: `mcpAuthorization` rules allow, deny or require per tool, and denied tools are removed from
`tools/list`. Its documentation states two limits plainly: "Tool arguments are not available during
authorization", and "A `deny` rule whose expression cannot be evaluated does not deny anything". The same
page sends argument-based decisions to `mcpGuardrails` processors, which read the call's parameters and
result and can reject or rewrite a call (CEL in process, or a remote policy server), and the schema
recommends `allow` or `require` rules over `deny`. A common assumption is that its budgets bound what an
agent can do to a system. They are LLM budgets in USD or
tokens ("charged after LLM responses"); for MCP tools the control is request rate limiting, with a
documented per-client, per-tool example. We did not find a human approval step in the standalone
configuration schema (searched for approval, elicit, human, consent); its Kubernetes resources and
commercial distributions were not checked. Audit is access logs, traces and metrics.

- **Takes.** The layering: Guard is designed to sit behind such a gateway as one MCP target (DESIGN.md
  section 2), and the practice of publishing the evaluation order (POLICY.md section 20).
- **Differs.** Purpose. To agentgateway a Kubernetes tool call is a tool name and JSON arguments. Guard's
  design decides on a typed action and the target's live state, executes it, and checks the result.
- **Ahead.** General MCP authentication and authorization, argument guardrails, federation of several MCP
  servers, tool filtering, rate limits keyed per client, and a released product at 1.8.

### 4.2 kube-handrail

**What it is.** Repository `bcfmtolgahan/kube-handrail`, maintained under that GitHub account. Apache-2.0.
Python 3.12 on AWS Lambda, infrastructure in Terraform. Version 0.1.0, dated 2026-11-17 in its changelog.
In its own words: "a set of MCP tools for Amazon EKS that lets an AI agent scale, restart, roll back and
tune the autoscaling of Deployments, and nothing more, through single-use plans that a human approves and
the server enforces. It is built for AWS DevOps Agent and works with any MCP client." It is built from
Lambda, DynamoDB, SSM, SNS, S3, Cognito and Bedrock AgentCore Gateway; we found no Helm chart and no path
off AWS in the documents read.

**What matters here.**

- *Actions and credentials.* Four typed actions (scale, restart and rollback of a Deployment, and
  `adjust_hpa`), each a non-mutating `plan_` tool and a mutating `apply_` tool. "No delete-class tools, no
  generic `apply_yaml`." The guard holds the Kubernetes credentials; the agent holds an OAuth client
  credential for the gateway.
- *Approval.* The plan stores a SHA-256 over the canonical JSON of the action and its arguments and pins
  the object's `uid`, `metadata.generation`, `spec.replicas` and pod-template hashes. Consumption is one
  conditional update: "Approval, argument match, separation of duties, expiry and single use are one
  atomic write." An approval is valid for 120 seconds, machine identities never approve, and a namespace
  can name its own approvers. The channel is outside the MCP gateway: an `approve_plan` MCP tool was
  rejected ("Any MCP client, including the requesting agent, could call it"), and so was MCP elicitation.
  The approver is shown the plan "from the server's own record ... not from text supplied by the agent."
- *Limits.* A blast-radius step, a cooldown per object, a flapping rule (no second reversal of direction
  inside a window), budgets per object, per agent and globally, freezes checked at plan and again at
  apply ("A plan approved before a freeze is therefore not applied during it."), and kill switches read
  on every apply that fail closed: a missing value or a read error stops the agent. Objects with Argo CD
  or Flux markers are refused. A scale of a Deployment that an HPA targets is refused at plan time; by
  its own statement that check is not repeated at apply.
- *At apply and after.* Policy, freeze, `uid`, `generation` and replicas are checked again, a server-side
  dry run precedes each patch, and budget units are "taken before the patch and not returned if the patch
  then fails". Each applied plan is checked once after a window and recorded as `healthy`, `degraded` or
  `unknown`. A revert exists for scale and HPA changes, when the human approved it with the plan, at most
  once.
- *Tests.* Adversarial cases are part of its suites; we found no formal model in the 40 files downloaded
  and keyword-searched (31 of them read, section 8).

Four points correct common assumptions about it:

1. Its PDB headroom is an approver warning that never blocks. From its impact preview: "Nothing in it
   blocks the plan; it is there for the approver."
2. It requires a human approval for every write (its scope record: "no write without a human approval
   pinned to its arguments"). The exception is a `client` approval mode that relies on the MCP client's
   own prompt, which its documents call "an evaluation and convenience mode".
3. Its audit record is write-once object storage, not a hash chain: one S3 object per record change under
   Object Lock, written by a separate identity. "A signed hash chain, approval receipts and anomaly
   detection are not part of it." An audit failure alarms and does not block.
4. Its admission policy bounds its own writer identity. It applies to "requests whose user is in the group
   `kube-handrail-writer`" and refuses replica counts outside the namespace's bounds. "Other users (the
   read Lambda, humans) and namespaces are not evaluated."

- **Takes.** With credit, every row of section 7 that names kube-handrail: the pin rule (they record that
  a plan pinned to `resourceVersion` "would almost always fail with conflict" while status churns), no
  refunds, no approve tool and no elicitation in MCP, a kill switch that fails closed, and the others.
- **Differs.** Items 2, 3, 5 and 6 of section 6. Also, in Guard's design: PodDisruptionBudget headroom is
  a blocking precondition for `delete_pod` and, against a budget with an absolute `minAvailable`, for a
  scale down (`pdb_no_headroom`); the outcome verdict
  starts from a baseline taken at commit, where kube-handrail takes one reading, by its own description
  ("a Deployment that was already failing is `degraded` after a change that did not cause it"); the
  hash-chained log covers refusals, and an audit write failure stops the service.
- **Ahead.** It is released and tested. It has per-namespace approvers, a flapping rule, an impact
  preview for the approver, a typed HPA action, a guard against undoing a manual change, a server-side
  dry run before each patch, and audit retention in storage its executor is denied. It never acts, and
  never reverts, without a human's approval given beforehand (section 6, the trade).

### 4.3 Kubernetes-MCP-Guard

**What it is.** Repository `mirusser/Kubernetes-MCP-Guard` (internal name "InfraGate"). Apache-2.0. C# on
.NET 10, with PostgreSQL and an OIDC provider. Its changelog runs from v0.0.1 (2026-05-03) to v0.0.9
(2026-05-23) plus an unreleased section; which release is latest is not verified. In its own words: "a
working reference implementation for a possible MCP mutation-approval profile, designed for early
technical evaluation in local or tightly controlled environments, not production-certified
infrastructure."

**What matters here.** An HTTP MCP gateway in front of a private MCP server that holds the kubeconfig.
Three typed operations (scale, restart, set image) and apply or delete of Deployment, Service and
ConfigMap manifests. Every exposed mutation needs a human. An approval binds two digests: an intent digest
over the executable mutation, and a review digest over the snapshot the reviewer was shown. Before
execution eight gates run, including both digests, a second server-side dry run and a live drift check:
"approval is necessary but not sufficient". The browser "renders the stored review snapshot, not
model-supplied approval text". Audit rows are hash-chained per component stream in PostgreSQL, by its
security model (its README still describes approval events as "written as JSONL streams"). It also
ships LLM-driven Observer, Planner and Executor agents.

One point corrects a common assumption: its default approval policy requires the approver to be the same
human as the requester. "Same-subject approval is the default approval policy: the approver must be the
same authenticated subject as the requester." What this prevents is the model approving: the human
confirms in a separate browser session. (Plans from its own Planner agent are approved by a member of an
operator group.) We did not find, in the documents read, budgets, cooldowns, freezes, a kill switch,
PodDisruptionBudget or HPA awareness, outcome verification, a formal model or an admission policy.

- **Takes.** The approval view's verified part comes from the stored record, never from agent text
  (DESIGN.md section 6); the commit step decides again against a fresh snapshot (evidence freshness excepted, POLICY.md section 20),
  as in "necessary but not sufficient".
- **Differs.** In Guard's design: no model, state database or identity provider inside Guard; no
  manifests; an automatic tier; an approver who must differ from the requester.
- **Ahead.** The review digest: Guard's v0.1 design binds the action hash and pins, and does not hash the
  approver's whole view as its own object. The repeated server-side dry run. A domain-neutral approval
  core. Running code with a safety end-to-end suite.

### 4.4 kytral-guard

**What it is.** Repository `Kytral/kytral-guard`; author field "Kytral (https://kytral.com)". Apache-2.0.
TypeScript on Node.js 22 or later. The changelog marks 0.1.0 as "Unreleased", and the npm registry
returned 404 for `kytral-guard` on 2026-12-08. In its own words: "The anti-catastrophe guard for AI
agents. Kytral Guard blocks destructive actions before they happen."

**What matters here.** Two points correct common assumptions: it is not Kubernetes-specific, and the agent
keeps its credentials. It runs on the agent's machine as the agent's user, as a pre-tool hook for coding
agents, a stdio MCP proxy or an SDK. Kubernetes appears as one entry in a catalog of destructive commands
(`kubectl delete` of namespaces, volumes and nodes, `drain`, `scale --replicas=0`, `helm uninstall`).
Decisions are allow, confirm or block, with allow as the default: "A guard that blocks routine work gets
uninstalled." A confirmation is bound to the request id and an arguments hash, counts once, and times out
as a refusal after 60 seconds by default. Its threat model is direct: "Kytral Guard is a control layer,
not a sandbox". The audit log is an HMAC-keyed chain with a signed tail marker, so removing lines from the
end is detected; a consistent rollback of log and marker is not, and the documents say that needs "an
anchor outside the machine". Its tests keep "every bypass ever found as a regression test".

- **Takes.** Known misses published beside the test results; the statement of what a chain alone cannot
  show; its reason for not journaling arguments whole, which led to redaction of agent text (section 7).
- **Differs.** Guard is designed as a server with its own identity that holds the write credentials and
  accepts a typed allow-list, where kytral-guard analyses free-form commands. The two are complementary:
  a client-side guard helps where a coding agent holds a human's kubeconfig.
- **Ahead.** Breadth (shell, SQL, files, cloud CLIs and MCP tools on a developer machine), and a keyed
  chain where Guard's v0.1 chain is unkeyed. It should not be scored against Kubernetes criteria it does
  not aim at.

### 4.5 mcp-guardrail-proxy

Two unrelated projects use this name. This section is about **bostonaholic/mcp-guardrail-proxy** (Rust).
The other, Enrique-S-J/mcp-guardrail-proxy (Python, MIT, 0.1.0), gates write-capable tools behind an
approval bound to the tool and arguments shown, and states the risk of its own approval channel: "Whoever
can write to the approvals directory can approve. That includes an agent that also has a filesystem or
shell tool." A similar name, Nishanthravula/mcp-guardrail, belongs to a redacting proxy (secondary
source).

**What it is.** Maintained under the GitHub account `bostonaholic`. `MIT OR Apache-2.0`. Rust. Version
0.5.0, dated 2026-11-16 in its changelog; 0.1.0 is dated 2026-11-05. In its own words: "A stdio proxy that
sits between an MCP host and an upstream MCP server. It checks each `tools/call` and `resources/read`
frame against a TOML policy and a session taint state, writes a redacted audit line, and then forwards the
frame or answers the host with a JSON-RPC error."

**What matters here.** Its organising idea is taint: once a session has read untrusted content, calls
that can send data out or run a shell are denied or held. It has no Kubernetes knowledge, holds no
credentials, and allows a call that matches no rule. No approver ships: "`require-approval` today leaves
the call pending." The audit line is written before the call is forwarded; there is no hash chain.

Its engineering method is the closest to Guard's in this survey. It has nine TLA+ specifications checked
with TLC. Every specification has a broken variant that must fail, some recording bugs the code once had.
For the smaller specifications TLC writes the state graph, the graph is committed, and a Rust test walks
the pure Rust state machine along every edge and fails where a variable differs. The main taint
specification is tied to the code by a hand-written Rust mirror that must report the same number of
distinct states. The limits are stated: small bounds, the I/O driver outside the walks, and "A broken
variant shows that one invariant per spec can fail, not all of them." Its README lists "Known false
positives and misses" beside a replay corpus of 11 scenarios.

- **Takes.** Graph-walk conformance as a stretch item beside log replay, known misses published beside
  the results, and audit-before-effect as an invariant, shared with the ODYS specification (section 7).
- **Differs.** Scope: it limits what a deceived model can send out through generic tools; Guard's design
  limits what any caller can do to a cluster. Its models cover taint flow, call judgement, session
  lifecycle and line framing; Guard's covers the kernel named in section 6, item 1.
- **Ahead.** Its link from specification to code exists and runs; Guard's is a plan. A graph walk covers
  every transition of the bounded model; Guard's v0.1 log replay covers the runs that were recorded.

### 4.6 mcp-firewall

At least five projects use this name or a close one. This section is about **ressl/mcp-firewall**, which
holds the PyPI name. The others: behrensd/mcpwall (TypeScript, Apache-2.0; its README is also served under
the path behrensd/mcp-firewall, so a rename is likely (not verified)), a rule proxy with no approval
step; venu1222g/mcp-firewall (Go, Apache-2.0), with name-based allow and deny lists;
VikingOwl91/mcp-firewall (npm `mcp-firewall` 1.0.0, MIT; features not verified); and zyom45/mcp-fw (PyPI
summary read, nothing else).

**What it is.** Maintained by Robert Ressl. AGPL-3.0-or-later with commercial licensing available. Python.
PyPI has 0.1.0 (2026-02-19); the repository is at 0.2.0a1 (2026-09-09), classified "Development Status ::
3 - Alpha". In its own words: "The open-source security gateway for AI agents... the WAF for AI agents."

**What matters here.** A stdio proxy around an MCP server, and an SDK mode in which "the gateway never
executes tools". It holds no credentials; the wrapped server inherits the environment. Policy is YAML over
tool patterns, argument globs and an agent label that its changelog calls a claim. Its desktop approvals
are careful: "Each pending record has a random ID and a SHA-256 binding over the session ID, call ID,
tool, agent and canonical arguments. A decision consumes that record once."; and "Oversized or
unrepresentable requests are denied instead of showing a truncated command." It says what an approval does
not show: "Admission approval is not proof that the tool ran successfully". The audit log is a SHA-256
chain with an optional Ed25519 signature per entry, and the documents state the limit that Guard's anchor
design addresses: "detecting deletion of a valid suffix additionally requires a trusted external
checkpoint of the expected chain head." No Kubernetes knowledge was found in the files read.

- **Takes.** A checkpoint of the chain head outside the log (section 7), and refusing to show an approver
  a truncated action.
- **Differs.** In Guard's design: one domain, typed actions, credentials held by Guard, requester
  identity from authentication, a check of what happened after the call.
- **Ahead.** Per-entry signatures, where Guard's v0.1 design leaves a keyed chain and signed checkpoints
  for later; breadth across any MCP server; response scanning, a dashboard and compliance reports.

### 4.7 AEGIS

Several things carry this name. This section is about **Justin0504/Aegis** ("AEGIS — The firewall for AI
agents"), chosen because it intercepts an agent's action before execution and returns allow, pending or
block. The others: acacian/aegis (PyPI `agent-aegis`, MIT), an in-process Python governance library;
Hyelzor/Project-Aegis (Apache-2.0), which governs AI workloads running on Kubernetes; and an analyst
framework of the same name, which is not software (secondary source).

**What it is.** "Built by Aojie (Justin) Yuan · USC FORTIS Lab". MIT. A TypeScript gateway with SDKs in
Python, TypeScript and Go. Its Helm chart carries application version 1.2.5; the PyPI package
`agentguard-aegis` is at 1.2.2 (2026-03-06). Its paper is arXiv:2603.12621; the README says version 2
(October 2026) withdraws the numbers of version 1.

**What matters here.** The SDK wraps each tool call in a check; the gateway returns a decision and the
agent executes with its own credentials. The paper states the consequence: "AEGIS does not defend against
an agent that bypasses the SDK entirely, and it does not defend the gateway host." A held call expires
after ten minutes and is then blocked. An allow yields an Ed25519-signed receipt over the check id, agent,
tool and a SHA-256 of the canonical arguments; consumption is left to the verifier: "A receipt is not an
authorization to call again: it carries the check id and an issue time, and a verifier that cares about
replay checks both." The decision path includes classifiers and an optional LLM reviewer. Traces are
hash-chained per agent (its README and paper differ on how much of each record the chain covers), and
chain heads are anchored every ten minutes into an RFC 6962 Merkle log with signed roots and external
witness countersignatures. We found no Kubernetes object semantics in the files read. It ships
adversarial evaluation harnesses and reports their results with the cost to task success.

- **Takes.** Anchoring the chain head outside the log (section 7); leading the approval view with
  facts, on its observation that "A reviewer shown an agent id and a JSON blob approves by default."
- **Differs.** In Guard's design: custody (Guard executes; the agent has no cluster credentials); a
  deterministic decision with no model in it; cluster state as the evidence; approvals consumed by Guard.
- **Ahead.** Signed receipts and a Merkle transparency log with witnesses, against Guard's unsigned chain
  with an anchor; reversibility classes and rollback sagas across tools; detection of calls induced by
  injected content, which Guard's design does not attempt; a published evaluation of running code.

### 4.8 hoop.dev

**What it is.** Repository `hoophq/hoop`, company-run (the licence names Decimals, Inc.). MIT, with a
private codec module that the sidecar needs to build and with licensed tiers, by its own description. Go.
Its documentation references Sidecar versions up to 1.306. The repository holds two products: a Sidecar
("An open-source sidecar. One binary, one config file, MIT.") and the older Gateway for human access to
infrastructure. It positions the Sidecar as "Not an MCP gateway. MCP gateways broker one interface. The
sidecar sits on the wire underneath."

**What matters here.** The Sidecar decodes wire protocols, Kubernetes API traffic among them, and applies
rules per statement. For Kubernetes either the lane holds the credential, or a proxy in front does and
the caller keeps its own token. Rules work on HTTP method, path and headers, and the documentation is
candid about intent headers: "A `curl -X DELETE` against the lane carries no `Kubectl-Command` and passes
`no-kubectl-delete`."

Its approval design is detailed. An approval matches "on the exact statement", and "An approval releases
one run." Time limits are optional: "An empty field means no limit". Approver policy has groups, minimum
approvals, distinct approvers and escalation. An agent-facing mode denies at once with an approval id; the
agent waits through tools that approve nothing, then resends the identical statement. Byte-exact binding
has a documented cost: `kubectl rollout restart` writes a timestamp, so a `match_ignore` option exists,
with the warning "The approval does not bind an ignored value." In the Sidecar a hold is reached through
an LLM risk analyzer. Its README lists the control plane's review queue ("approve, reject, retry") as
"Not built" while its documentation describes approving there; which is current is not verified. The
audit record is written before the forward: "a crash between the two cannot lose the record of the
statement that caused it." We found no hash chain, no reading of target state and no
admission component in the pages read.

- **Takes.** Binding an approval to a canonical typed action, so that volatile bytes such as a restart
  timestamp never enter the binding; the record before the effect; the wait pattern for agents; and its
  explicit treatment of when an approval is spent. With `spend_approval_on: accepted` hoop spends it on
  a 5xx "because the upstream can do the work before it fails" and returns it on a 4xx; Guard's design
  spends it at the start of execution whatever the API server answers.
- **Differs.** In Guard's design: typed actions and an executor, where hoop inspects arbitrary traffic;
  deterministic policy decides whether a human is needed, where hoop's Sidecar reaches a hold through its
  LLM analyzer (its Gateway uses regex guardrails and per-command access requests); expiry is mandatory.
- **Ahead.** Approver groups, minimum and distinct-approver counts, escalation, chat delivery of reviews,
  many protocols beyond Kubernetes, and approval workflows that have shipped.

## 5. The wider landscape

**Kubernetes MCP servers and agents.** These give an agent Kubernetes tools, and the careful ones describe
their own safety switches plainly. Guard's design starts from the boundary they point to: RBAC on an
identity that belongs to Guard, with the verbs its actions need.

- containers/kubernetes-mcp-server (Go, Apache-2.0) has `read_only`, `disable_destructive`, deny lists and
  `confirmation_rules` that ask through MCP elicitation; if the client cannot elicit, "the call proceeds
  unless `confirmation_fallback` is `"deny"` (the default is `"allow"`)". Of these settings it says: "They
  do not change the cluster permissions of the identity the server authenticates as", and "Kubernetes RBAC
  on the identity this server authenticates as is the access control to rely on."
- Azure/aks-mcp (MIT) says its access level "is a guardrail to reduce accidental damage from an AI
  assistant that misinterprets a request. It is not a security boundary".
- Flux159/mcp-server-kubernetes (MIT) offers tool filters, and we found no approval mechanism in its two
  READMEs. GoogleCloudPlatform/kubectl-ai (Apache-2.0) asks for confirmation "for resource-modifying
  commands"; whether that applies in its MCP server mode is not verified. kagent's tool server
  (Apache-2.0) has a flag that disables write tools; its agents can list tools that pause for approval
  (secondary source).

**Admission policy engines.** ValidatingAdmissionPolicy (stable since Kubernetes 1.30), Kyverno and OPA
Gatekeeper judge one API request at a time, before persistence, from every client. That position is their
strength, and Guard's design uses it for bypass resistance. It is a different question from Guard's:
admission has no notion of an agent's intended action, a human approving this change, a budget that
depends on what happened earlier, or whether the cluster was better afterwards, and by the Kubernetes
documentation "Admission controllers do not (and cannot) block requests to read". These engines can be
extended with parameters, external data and webhooks, so the point is about position in the request path,
not about what admission could be made to do. They are complementary layers.

**Formal methods for guardrails and infrastructure.** bostonaholic/mcp-guardrail-proxy is in section 4.5.
OpenClaw documents TLA+ and TLC models of "authorization, session isolation, tool gating, and
misconfiguration safety"; one documented claim covers an approval step whose tokens prevent replay, in
the model. It says the work is "not a proof that OpenClaw is secure"; the models repository was not
reachable (not verified). Cedar, an authorization policy language implemented in Rust,
has "the Lean formalization of, and proofs about, Cedar" and differential random testing "between the
formalization and Rust production implementation"; Guard's log-replay conformance is in the same family
of technique, with a weaker result. Anvil is "A framework for building and formally verifying Kubernetes
controllers" in Rust on Verus; it proves properties of the Rust code, a stronger claim than Guard's
design makes, about a different property. AgentSpec is "A framework for enforcing safety in LLM agents via
user-defined rules": runtime enforcement, not formal verification. Three papers were seen by title and
not read, so they are not characterised here (secondary source): AgentVerify, NOMOS, and "Formal Runtime
Verification for Tool-Using LLM Agents".

## 6. Position

**What Guard's design adds.** Items 1 to 5 are the five differentiators of DESIGN.md section 12, in its
order; item 6 is outside the five.

1. A TLA+ model of the approval, budget, cooldown, freeze, STOP, compensation and crash-recovery kernel,
   checked with TLC within stated bounds, with a mutant for every tagged guard and a conformance checker
   that replays the real audit log. Both exist in v0.1 (`formal/`, `guard audit conform`; DESIGN.md
   section 12.1): the bounds are small, the model is kept in step with the code by hand, and the
   conformance rules take their names from the model's invariants without reading the specification. The
   wording is "model-checked within stated bounds and conformance-checked"; it is not a proof of the Rust code. We found TLA+ with TLC in bostonaholic/mcp-guardrail-proxy, for a
   taint-tracking proxy, and in OpenClaw's documentation (one of whose claims is a modelled approval with
   replay prevention; the models were not reachable), and no formal model in the documents read for the
   other seven projects. Two searches for a published TLA+ model of an approval and budget kernel
   for Kubernetes actions found none; that is absence within those searches, not proof of absence.
2. An automatic tier gated on evidence and live preconditions: a restart or a delete_pod must be
   warranted by the cluster's current state (a healthy target is refused). A scale up and an uncordon of
   a Guard-cordoned node are not judged for need: they are bounded, not health-gated (replica and step
   limits, the HPA rule, GitOps ownership, budgets and cooldowns). A scale that lowers the replica count
   needs a human by default (`actions.scale.decrease`, POLICY.md section 17). kube-handrail and
   Kubernetes-MCP-Guard require a human for every mutation, kube-handrail's PodDisruptionBudget headroom
   is an approver warning that never blocks, and we did not find a warranted-action check in either.
3. A before-and-after outcome verdict, with compensation for scale, rollback and cordon. kube-handrail
   takes one reading after the change, by its own description, and reverts scale and HPA changes when
   pre-approved; we did not find verification of the resulting state in the other seven. Aegis has
   reversibility classes and rollback sagas across tools, on a result its SDK reports (section 4.7).
4. A red-team corpus that ships with the project, runs in CI, and produces a scorecard with a
   known-misses section. Others ship adversarial tests, and some publish results (bostonaholic prints its
   replay-corpus figures and lists known misses; Aegis reports benchmark results with their cost). We did
   not find, in the Kubernetes action guards read, a published scorecard of attacks on the guard itself.
5. Admission policies aimed at identities other than Guard, so that the API server rejects workload
   writes in a labelled namespace from a non-exempt identity, plus a STOP that the API server enforces
   against Guard's own identity. This is untested design, to be confirmed on kind at checkpoint (c). The
   chart installs the policies aimed at others observing (`[Warn, Audit]`), and they reject once set to
   `[Deny]`; the STOP binding is always `[Deny]`.
   kube-handrail's policy bounds its own writer (replica bounds; the same kind of backstop as Guard's
   STOP policy); we found no admission policy in the other seven.
   SECURITY.md section 6.3 lists what still gets through.
6. Packaging: one static binary, one Helm chart, no cloud services, for Kubernetes 1.33 and later (v0.1
   CI tests 1.37 only). kube-handrail is built on AWS services for Amazon EKS.

**What Guard does not claim.**

- That any mechanism in the kube-handrail list of section 2 is new, including approvals bound to the
  exact request, single use and expiry, or that a hash-chained audit log is a differentiator.
- That model checking a guardrail is new, or that Guard's Rust code will be proven (section 5).
- That Kubernetes MCP servers lack human confirmation, or that admission engines could not be extended
  toward some of this.
- Anything about adoption or maturity relative to the others, or that a scorecard is proof.

**Where others are ahead of Guard's v0.1 design.** The **Ahead** entry of each project in section 4 has
the list. In short: approver groups and distinct-approver counts (hoop); per-namespace approvers, a
flapping rule, an impact preview and S3 Object Lock retention (kube-handrail); signed receipts and a
Merkle transparency log with witnesses (Aegis); a signature or a key on the chain (ressl/mcp-firewall,
kytral-guard); the review digest and the repeated server-side dry run (Kubernetes-MCP-Guard); general MCP
authorization, which can sit in front of Guard (agentgateway). Guard v0.1 has no separate flapping rule:
per-target cooldown and per-target budget bound oscillation. A flapping rule, a keyed chain and signed
checkpoints are later items for Guard.

**The trade Guard makes on purpose.** kube-handrail's rule is that every write needs a human, and its
roadmap treats relaxing that as a change to a central non-goal. Guard's design accepts more risk in
exchange for unattended remediation: a low-risk action runs without a human when the policy puts it in
the automatic tier, the agent supplied fresh evidence, the live preconditions of DESIGN.md section 9 pass,
and the budgets, cooldowns, freezes and STOP allow it. What bounds that risk is the precondition check
repeated at commit, the token buckets, the outcome verdict and compensation where an inverse exists.
Rollback and `terminate_db_connections` keep an approval floor that policy cannot lower, a scale that
lowers the replica count needs a human by default (`actions.scale.decrease`, which an operator may set to
`allow`), and an operator who wants kube-handrail's rule can set `always_require_approval` for a
requester. This is a choice with a cost, and a reader who prefers the stricter rule is not wrong.

## 7. Ideas adopted from prior art

Three rows were already rules of the ODYS source Guard ports (DESIGN.md section 15) and are listed because
the projects named reached the same rule: the record before the effect, audit-before-effect as an
invariant, and the approval bound to a typed action. From hoop the last takes only that volatile values,
such as the restart timestamp, stay out of the hash.

| idea | source | where it lands in Guard's docs |
|---|---|---|
| No `resourceVersion` pin across a human wait: the approval pins the UID and the facts shown, and the write carries `uid` and `generation` as read at commit; `resourceVersion` from that read is the fallback where a JSON Patch `test` cannot be used (which writes those are is to be confirmed on kind at checkpoint (c)) | kube-handrail | DESIGN.md sections 6 and 8 |
| No refunds: a budget debit made when execution starts is never returned, whatever the API server answers | kube-handrail | POLICY.md section 9; DESIGN.md section 5 |
| An approval is spent when the kernel accepts the action for execution, in the start record, and stays spent if the API server rejects the call | kube-handrail (atomic consume before the patch); hoop (documents when an approval is spent; Guard's design is stricter on 4xx answers) | DESIGN.md sections 5 and 6 |
| Approval views rendered from the server's record; agent text escaped, capped and labelled | kube-handrail, Kubernetes-MCP-Guard | DESIGN.md section 6; SECURITY.md sections 5.2 and 7 |
| Never show an approver a truncated action | ressl/mcp-firewall | DESIGN.md section 6; SECURITY.md section 5.2 |
| No approve tool and no elicitation in MCP | kube-handrail (rejected both, with reasons) | API.md section 12; SECURITY.md section 5.3 |
| A checkpoint of the chain head outside the log, because a chain alone cannot show that the newest records were deleted. Guard's design also makes its in-cluster anchor the commit point: a record that grants or consumes something takes effect only once anchored | ressl/mcp-firewall (states the limit); Aegis (anchors chain heads); kytral-guard (tail marker, and its limit) | DESIGN.md sections 7 and 11; SECURITY.md section 5.6 |
| Known misses published beside the results | bostonaholic/mcp-guardrail-proxy; kytral-guard (`todo` tests) | DESIGN.md section 12.4 |
| Graph-walk conformance: walk TLC's state graph through the Rust kernel, as a stretch item | bostonaholic/mcp-guardrail-proxy | DESIGN.md sections 12.1 and 16 |
| Audit-before-effect as a named invariant | bostonaholic/mcp-guardrail-proxy (`CompleteAuditTrail`) | DESIGN.md section 12.1 (`EveryExecutionAudited`) |
| A kill switch that fails closed: a STOP signal that cannot be read counts as engaged | kube-handrail | POLICY.md section 15; DESIGN.md section 4 |
| A freeze re-checked at apply, so an approval given before a freeze that blocks (`during: block`, the default) does not run inside it | kube-handrail | POLICY.md section 12; DESIGN.md section 12.1 (`NoActionDuringFreeze`) |
| User-Agent carrying the action id, to join Guard's log with the API server audit log | kube-handrail | DESIGN.md section 8 |
| `app.kubernetes.io/instance` alone is not a GitOps marker | kube-handrail (same rule, same reason) | POLICY.md section 14 |
| Approval bound to a canonical typed action, not to request bytes | hoop (the cost of byte-exact binding, `match_ignore`) | API.md section 4 |
| Record written and synced before the effect | hoop, Enrique-S-J/mcp-guardrail-proxy, Kubernetes-MCP-Guard | DESIGN.md section 7 |
| Credential-shaped strings redacted from agent text before it is stored or shown | kytral-guard (arguments not journaled whole, which raised the question); kube-handrail (pattern redaction of cluster text); bostonaholic/mcp-guardrail-proxy (pattern redaction in its audit line) | DESIGN.md section 7; SECURITY.md sections 5.2 and 5.6 |
| Guard placed behind a general MCP gateway | agentgateway | DESIGN.md section 2 |

## 8. Sources

Files read on 2026-12-08, as raw files under `https://raw.githubusercontent.com/<owner>/<repo>/<branch>/`
(branch `main` unless noted). A name without an extension is a `.md` file, except `Makefile` and the hoop
documentation pages, which are `.mdx`. Braces group files in one directory. Registry records are full
URLs. Licence files were read where reachable and are not listed again; for Hyelzor/Project-Aegis and
VikingOwl91/mcp-firewall the licence is as their README or registry record states it.

**agentgateway.** agentgateway/agentgateway: README, SECURITY, Cargo.toml, go.mod, `Makefile`,
schema/{README, config, cel}, fuzz/Cargo.toml, architecture/README. agentgateway/website: hugo.yaml,
content/blog/2026-12-01-agentgateway-v1.8.1, assets/agw-docs/{pages/landing, snippets/about-agw,
pages/agentgateway/mcp/mcp-guardrails-overview}, content/docs/standalone/latest/documentation/{
configuration/security/authorization/mcp-authz, configuration/resiliency/rate-limits,
mcp/mcp-target-policies, mcp/mcp-observability, mcp/guardrails/cel}.
`https://crates.io/api/v1/crates/agentgateway`.

**kube-handrail.** bcfmtolgahan/kube-handrail: README, CHANGELOG, SECURITY, pyproject.toml, mcp/CONTRACT,
mcp/classification.json, tests/integration/README, mcp/contract/{approval-api, verification, audit,
identity, freezes, admission-network, history-checks, impact, sentinel, change-ref, untrusted-output,
restart-rollback, adjust-hpa}, docs/{guards, roadmap, testing, releasing, quickstart, deploy,
history/milestones}, docs/adr/{0001-scope, 0002-server-verified-approval, 0006-admission-policy,
0007-durable-audit-record}.

**Kubernetes-MCP-Guard.** mirusser/Kubernetes-MCP-Guard: README, CHANGELOG, SECURITY, CONTEXT,
deploy/minikube/rbac.yaml, tests/InfraGate.Safety.E2E.Tests/README, docs/{security-model,
mutation-approval-profile, mutation-approval-flow, tool-permissions, roadmap, observability-model,
setup-guide, architecture, configuration, releasing, devs-readme, demo-failing-deployment,
adr/0020-audit-outbox-architecture}, src/{InfraGate.Approvals/README, InfraGate.KubernetesAdapter/README,
InfraGate.KubernetesAdapter/Policy/README, InfraGate.McpGateway/README}.

**kytral-guard.** Kytral/kytral-guard: README, SECURITY, CHANGELOG, package.json, docs/{threat-model,
audit-log, mcp-proxy, policy, plugins}. `https://registry.npmjs.org/kytral-guard`.

**mcp-guardrail-proxy.** bostonaholic/mcp-guardrail-proxy: README, VISION, AGENTS, CHANGELOG, INSTALL,
Cargo.toml, specs/README, specs/McpGuardrailTaint.tla, policies/default-policy.toml,
src/{control_plane.rs, proxy.rs, telemetry.rs}, fixtures/replay-corpus.json.
Enrique-S-J/mcp-guardrail-proxy: README, pyproject.toml.
`https://crates.io/api/v1/crates/mcp-guardrail-proxy`.

**mcp-firewall.** ressl/mcp-firewall: README, ARCHITECTURE, CHANGELOG, SECURITY, pyproject.toml,
docs/{policies, desktop-approvals, security-fixes-2026-09, compliance}, mcp_firewall/audit/logger.py,
mcp_firewall/proxy/stdio.py. behrensd/mcpwall: README, CHANGELOG, package.json. venu1222g/mcp-firewall:
README, go.mod. `https://pypi.org/pypi/mcp-firewall/json`, `https://pypi.org/pypi/mcp-fw/json`,
`https://registry.npmjs.org/mcp-firewall`, `https://registry.npmjs.org/mcpwall`,
`https://crates.io/api/v1/crates/mcp-firewall`.

**AEGIS.** Justin0504/Aegis: README, SECURITY, COMMERCIAL, CHANGELOG, package.json,
docs/{ARCHITECTURE, TESTING}, charts/aegis/Chart.yaml, packages/gateway-mcp/src/api/check.ts,
packages/gateway-mcp/src/services/receipts.ts, packages/sdk-python/agentguard/receipts.py,
research/compat/shoot_demo_flow.sh, research/paper-arxiv/aegis.tex. acacian/aegis: README.
Hyelzor/Project-Aegis (branch `master`): README. `https://pypi.org/pypi/agentguard-aegis/json`,
`https://pypi.org/pypi/agent-aegis/json`.

**hoop.dev.** hoophq/hoop: README, sidecar/go.mod, sidecar/README. hoophq/documentation: docs.json,
introduction/getting-started, core-concepts/{sidecar, control-plane}, gateway/overview,
setup/{architecture, license-management}, learn/features/{access-requests/action, access-requests/jit,
mcp-server, session-recording}, quickstart/cloud-services/kubernetes/kubernetes, snippets/EnterpriseLimit,
setup/configuration/hoop-sidecar/{protocols/kubernetes, protocols/mcp, agent-approvals, risk-analysis,
policy-rules, service-accounts}.

**Wider landscape.** containers/kubernetes-mcp-server: README, docs/configuration.
Flux159/mcp-server-kubernetes: README, ADVANCED_README. GoogleCloudPlatform/kubectl-ai: README,
docs/mcp-server, pkg/tools/{kubectl_tool.go, kubectl_filter.go}. kagent-dev/kagent, kagent-dev/tools,
Azure/aks-mcp, kyverno/kyverno, cedar-policy/cedar, cedar-policy/cedar-spec, anvil-verifier/anvil: README.
open-policy-agent/gatekeeper and haoyuwang99/AgentSpec (branch `master`): README. kubernetes/website:
content/en/docs/reference/access-authn-authz/{validating-admission-policy, admission-controllers}.
openclaw/openclaw: docs/security/formal-verification. `https://registry.npmjs.org/kubernetes-mcp-server`,
`https://registry.npmjs.org/mcp-server-kubernetes`.
