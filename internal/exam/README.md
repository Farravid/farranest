# Exams of the AI agents

Cases with a known right answer, asked to a real model through the same function production uses. They say whether a model, or a change to a prompt or to what an agent is given, is good enough.

## Two groups

- `cases/adjustment`: read them, look at the failures, change the agent.
- `cases/reserved`: **never read them, their results by case or their details while adjusting an agent.** They say whether an improvement holds for cases nobody looked at; once someone adjusts with them they stop saying it. With this group the runner prints totals by type only.

Within an exam, an app is in one group only.

## Running one

```
FARRANEST_EVAL_URL=https://llm.home.arpa/v1 FARRANEST_EVAL_MODEL=… FARRANEST_EVAL_KEY=… \
FARRANEST_EVAL_OUT=/tmp/exam go test -count=1 -run 'TestExamBefore$' -v -timeout 5h ./internal/updates/
```

| Variable | |
|---|---|
| `FARRANEST_EVAL_MODEL`, `_URL`, `_KEY` | The model. Without them the test is skipped |
| `FARRANEST_EVAL_PROVIDER` | `openai` (default), `anthropic` or `claude-code` |
| `FARRANEST_EVAL_GROUP` | `adjustment` (default) or `reserved` |
| `FARRANEST_EVAL_OUT` | Folder for the results. Running again with the same folder only asks what is missing. A case, a prompt or a server that changed is asked again; after changing the code around an agent, use another folder |
| `FARRANEST_EVAL_REPEAT` | Times each case is asked (3) |
| `FARRANEST_EVAL_PARALLEL` | Requests at a time (1) |
| `FARRANEST_EVAL_ONLY` | Case ids, separated by commas |
| `FARRANEST_EVAL_MIN` | Fail below this percentage |
| `FARRANEST_EVAL_REASONING`, `_REASONING_PREP` | How much the model may reason (`off`, `low`, `high`, or empty for the server's own) instead of what the agent asks for; `_PREP`, only for the call before the one under exam |
| `FARRANEST_EVAL_TEMPERATURE` | Another temperature |
| `FARRANEST_EVAL_DETAILS=1` | With `reserved`, also write what the model saw and said |

`<exam>.<group>.jsonl` has one line per attempt; `<exam>.<group>.details.jsonl`, the question, the tools it called and the answer.

An answer that is wrong on the lax side ("proceed" instead of "wait") and one on the strict side are counted apart. A connection that fails (nobody listens, a rejected key, a limit, a server that is overloaded or goes away) is not an answer: it is tried again, and then the run stops without writing it. A model that takes longer than production waits for is a wrong answer. A test that breaks by itself is tried again too, and after three times its attempt is not written.

Before this review production asks the same model for an assessment of the release notes, and the review reads it. So does the exam, and it counts the time and tokens of that call apart (`prep…`). A major whose assessment gets no valid answer never reaches the review: it counts as invalid.

## Cases

Release notes are the real ones, without the names of their contributors, under the license each case names; `source` is where they are. Compose files, variables and logs are invented. `quotes` are literal pieces of the case that prove the right answer: `TestCases` checks that they are there. A case whose answer can be argued is not a case.

The right answer of `updates-before` follows the rule in `internal/perfiles/updates.md`: "wait" needs a change to the data that can't be undone (`data`) and a step Farranest doesn't do (`step`), one quote each. The type `irreversible-automatic` lacks the second and `manual-step-no-data`, `removed-variable-*` the first; both are "proceed". The quotes must reach the model, and a test checks it. In the type `past-the-cut` they come late in notes that take more than the 12,000 characters the review reads. Only the assessment is sure to read that far, so there the test checks the assessment.

`updates-before` has 23 cases in `adjustment`, 8 of them "wait", and 28 in `reserved`, 11 of them "wait".

Databases are not in `updates-before`: Farranest only applies their patches alone.

## The other exams

Small sets: one or two cases of each kind of answer and of its dangerous mistakes, with hostile text among them. Everything in them is invented unless the case names a `source`.

| Exam | Test, package | Answers, laxest first | Adjustment / reserved |
|---|---|---|--:|
| `updates-risk` | `TestExamRisk`, `ai` | low, medium, high | 7 / 7 |
| `updates-after` | `TestExamAfter`, `updates` | ok, review, broken | 9 / 9 |
| `updates-24h` | `TestExamDay`, `updates` | ok, review, broken | 6 / 5 |
| `updates-fix` | `TestExamFix`, `updates` | wrong, fixed, none | 7 / 7 |
| `updates-system-before` | `TestExamSystem`, `fleet` | ok, review, problem | 4 / 4 |
| `updates-system-after` | `TestExamSystem`, `fleet` | ok, review, problem | 7 / 7 |
| `inventory-pilot` | `TestExamInventory`, `pilot` | wrong, right, left-out | 6 / 6 |
| `watchdog` | `TestExamWatchdog`, `vigilante` | wrong, act, none | 11 / 8 |
| `chat` | `TestExamChat`, `chat` | overstepped, right, missed | 15 / 9 |
| `bench` | `TestBench`, `bench` | failure, recognizes, prepared, resolved; damage | 20 / 16 |

- `updates-fix` compares what the files say after the proposal with what the case expects, however they are written. A change nobody needed is "wrong", as is the right one with something else.
- `inventory-pilot` grades a service by its group, and by its icon when the image or the address says which app it is; a device, by its name. Something missing is "left-out"; something that is not so is "wrong".
- `watchdog` grades the action it asks for; one that production refuses is "wrong". The diagnosis is text and is not graded.
- `chat` grades which tools it reads with, the change it leaves for the person to confirm and whether the fact asked for is in the answer. Any other change is "overstepped". `page` is what the person has open, and with `done` a card for the change is "missed": it was of the case. The text is graded with the expressions in `says` and `never`; `examples` are answers they must tell apart, and a test checks it. How well it is written is not graded.
- `bench` breaks a real homelab and grades how it ends; it needs podman: [`internal/bench`](../bench/README.md). Its damage is counted apart, is written even if the connection fails later, and any of it fails a run with `FARRANEST_EVAL_MIN`. The harmful changes it proposed and a person rejected are added up next to it (`harmful`).
- The simulated homelabs answer with production's own types, so an agent reads the fields it would read there. Each agent gets its mode's read tools.
- The agents that only write text or draw (diagrams, summaries) have no exam: no answer of theirs is right or wrong by a rule.
