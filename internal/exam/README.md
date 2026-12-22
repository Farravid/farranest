# Exams of the AI agents

Cases with a known right answer, asked to a real model through the same function production uses. They say whether a model, or a change to a prompt or to what an agent is given, is good enough.

## Two groups

- `cases/adjustment`: read them, look at the failures, change the agent.
- `cases/reserved`: **never read them, their results by case or their details while adjusting an agent.** They say whether an improvement holds for cases nobody looked at; once someone adjusts with them they stop saying it. With this group the runner prints totals by type only.

An app is in one group only.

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
| `FARRANEST_EVAL_DETAILS=1` | With `reserved`, also write what the model saw and said |

`<exam>.<group>.jsonl` has one line per attempt; `<exam>.<group>.details.jsonl`, the question and the answer.

An answer that is wrong on the lax side ("proceed" instead of "wait") and one on the strict side are counted apart. A connection that fails (nobody listens, a rejected key, a limit, a server that is overloaded or goes away) is not an answer: it is tried again, and then the run stops without writing it. A model that takes longer than production waits for is a wrong answer.

Before this review production asks the same model for an assessment of the release notes, and the review reads it. So does the exam, and it counts the time and tokens of that call apart (`prep…`). A major whose assessment gets no valid answer never reaches the review: it counts as invalid.

## Cases

Release notes are the real ones, without the names of their contributors, under the license each case names; `source` is where they are. Compose files, variables and logs are invented. `quotes` are literal pieces of the case that prove the right answer: `TestCases` checks that they are there. A case whose answer can be argued is not a case.

The right answer of `updates-before` follows the rule in `internal/perfiles/updates.md`: "wait" needs a change to the data that can't be undone (`data`) and a step Farranest doesn't do (`step`), one quote each. The type `irreversible-automatic` lacks the second and `manual-step-no-data`, `removed-variable-*` the first; both are "proceed". The quotes must reach the model, and a test checks it. In the type `past-the-cut` they don't on purpose: they come after the 12,000 characters of notes the review reads, and only the assessment reads that far.

`updates-before` has 23 cases in `adjustment`, 8 of them "wait", and 28 in `reserved`, 11 of them "wait".

Databases are not in `updates-before`: Farranest only applies their patches alone.
