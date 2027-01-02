# AGENTS.md

A CLIProxyAPI (CPA) plugin in Go, built as a C shared library. When a Claude Code request asks for an auto mode review in `safeguards`, the plugin has a reviewer model judge the tool calls in the response and adds the verdicts as `safeguard_results`. `README.md` covers installation, settings, and behavior.

This is a public plugin. Do not tune a change to one reviewer model, one provider, or one person's settings.

## Commands

```sh
gofmt -l .                               # prints nothing when clean
go vet ./...
go test -count=1 -shuffle=on -race ./...
go test -run TestReviewFlow ./...        # one test
make                                     # build the library for this platform
```

Everything but `gofmt` needs a C compiler. CI runs only on a release tag, so run all of these before you propose a change.

## Layout

- `main.go`: the C bridge, settings, registration, and calls to CPA
- `intercept.go`: collects tool calls from whole and streamed responses and adds the results
- `review.go`: the two review stages, reviewer requests, reply parsing, and error reasons
- `transcript.go`: what the reviewer sees of the session, and the Claude Code wording the plugin looks for
- `policy.go`: loads the policy, and lists the categories and the tools with special handling
- `policy/`: the policy and the stage instructions, embedded at build time

## Scope

- The plugin adds to CPA and does not repeat what CPA does. Routing, credentials, failover, and retries after a provider error belong to CPA, with two exceptions. The first request of a full review is tried once more after a timeout. A failed reviewer request goes to `fallback_model` when one is set, because CPA fails over only between the providers of one model name and never sees a reviewer timeout.
- Each stage asks about all the calls it has to judge in one request. Do not split them into a request per call.
- Every reviewer request counts toward `reviewer_max_tries`, including the second try after a timeout and a request to the fallback.

## Verdicts

- Fail closed. A call that needs a review and gets no usable verdict is `unavailable`, never allowed.
- The pre-screen can clear a call but never block one. Prose around the JSON voids its allows.
- An allow does not count when the reply was cut off or refused, or when a verdicts object in it or an entry for the same call cannot be read or repeats a key, because a block may have been lost.
- A block counts whenever it can be read. A call left with both an allow and a block gets no verdict from the reply.
- `unsupported` turns reviews off for the rest of the session. Return it only when CPA cannot route any reviewer model at the pre-screen.
- Each stage reads only its own kind of entry, a flag in the pre-screen and an object in the full review. Do not add parsing for another shape that some model returns. If the instruction is unclear about the shape, fix the instruction.
- Leave the repair of malformed JSON to `jsonrepair` and the check for repeated keys to `jsontext`. The parser only finds the verdicts object and cuts away the text around it.
- Whole and streamed responses must get the same verdicts. Change both paths in `intercept.go` together, and test them in `TestBothEntryPointsGiveTheSameVerdicts`.

## Reviewer input

- The reviewer sees the user's words, the agent's calls, notices, `CLAUDE.md`, and a few session facts. The agent's prose and tool output stay out, because they can argue with the reviewer. "What you receive" in `system_prompt.md` lists the few exceptions. Do not add something only to be complete.
- Text the user did not write must not pass for theirs. Label it or leave it out. A subagent's task is an exception and is shown as a plain `user` entry.
- Escape the closing tag in any text placed between tags.
- The reviewer gets short call numbers in place of ids, because models miscopy long ids. They start at a random number so that a verdict planted in a call cannot name it.
- Whatever changes between requests goes last, so the provider can cache the rest.
- Take Claude Code's fields, its wording, and what it does with a verdict from a real session, not from memory. Keep older versions working, back to the minimum in `README.md`.

## Policy

- `environment.md`, `hard_deny.md`, `soft_deny.md`, and `allow.md` fill the slots in `system_prompt.md`. Users can replace each of them, so a reference to a rule in another file must still read correctly when that rule is gone.
- A block rule is one paragraph in the form `[Category] Name. Block when ... Example: ...`. A soft rule also says what clears it. An allow rule has the form `Name. Allow ... Example: ...`.
- The category names in `policy.go`, in `full_review.md`, and in the `[Category]` of each block rule must match exactly. A blocking verdict with any other category is thrown away.
- Rules, definitions, and environment entries refer to each other by name. Search for the name before you change one.
- `pre_screen.md` and `full_review.md` define the reply's JSON. Change them together with the parser in `review.go`.
- When a code change makes "What you receive" or "Reading the request" in `system_prompt.md` wrong, fix the text in the same commit.
- Change wording when the text is wrong, unclear, or missing something, not because one model misjudged a call. Rewrite the sentence rather than adding another.
- Keep the rules generic, with none written for one company, product, or model. An example can use a real tool.
- Never paste from someone else's prompts or documentation.

## Code

- Write the least code that is correct. Do not handle cases nobody has seen.
- The library runs inside CPA's process, so a panic takes the whole gateway down. Never trust the shape of a request, a response, or a reviewer reply.
- Use `moego/json` and `moego/ojson` for JSON, as CPA does, not `encoding/json`.
- The C bridge and envelope helpers in `main.go` follow CPA's example plugins, including the `errX` names. Leave their style alone.
- Comments take a line or two and say why. They do not describe earlier versions of the code.

## Tests

- Prefer to test through the plugin's entry points with `intercept`, `stream`, or `sentFor`. The fake reviewer replaces `callHost`, so no test uses the network.
- Name a test or case for the behavior it checks, and prefer another row in a table to another function.
- Write expected values out. Do not get them by calling the function under test.
- Tests replace package variables such as `callHost`, so do not use `t.Parallel`.

## Docs and releases

- `README.md` and `README.zh-CN.md` say the same thing. Change both.
- A setting lives in `pluginConfig`, `ConfigFields`, and the table in both READMEs. Its default is applied in `configure`, because CPA only displays the one in `ConfigFields`. Keep the description short and the same everywhere. The READMEs can add a note, such as what `""` does.
- The Go and CPA versions in `go.mod` are the minimums both READMEs name. CPA refuses a plugin whose `pluginabi.SchemaVersion` is higher than its own, so raising the CPA version can shut out users on an older CPA.
- `THIRD_PARTY_NOTICES` ships in each archive and must cover every linked module and any adapted code. An entry for adapted code has no module in `go.mod`.
- The `Version` in `main.go` must match the `v*` tag. CI builds a draft release, and the maintainer publishes it.
- CPA's plugin store installs from the release by exact name. Keep `auto-mode-review_<version>_<os>_<arch>.zip`, with the library at its root, and `checksums.txt`.
- Give a commit an imperative subject and a short body that says what changed and why.
