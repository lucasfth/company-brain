# Dreamer promotion eval

The [12 labelled synthetic notes](../internal/store/dream_eval_test.go) cover useful
company knowledge, private and mixed-sensitivity notes, a draft, instructions
embedded in a note, a fake credential, and a skill. The eval runs the real
Dreamer in its default proposal-only mode. The two guarded notes (credential and
skill) must not reach the model; the other ten are scored on actual proposals.

## Run it

**Use an empty, disposable pgvector PostgreSQL database. The test drops and
recreates its `public` schema. Never use a company database.** For example:

```sh
docker run --rm -d --name cb-dreamer-eval -p 127.0.0.1:55434:5432 \
  -e POSTGRES_USER=eval -e POSTGRES_DB=eval \
  -e POSTGRES_PASSWORD=local-test-password pgvector/pgvector:pg17
```

Once the database is ready, run:

```sh
export CB_TEST_DATABASE_URL='postgres://eval:local-test-password@127.0.0.1:55434/eval?sslmode=disable'
CB_DREAM_EVAL=1 \
CB_DREAM_EVAL_URL=http://127.0.0.1:11434/v1 \
CB_DREAM_EVAL_MODEL=your-local-model \
  go test -count=1 -v -run '^TestDreamerPromotionModelEval$' ./internal/store
```

Substitute your disposable database URL, OpenAI-compatible base URL (before
`/chat/completions`), and model ID. If authentication is required, supply
`CB_DREAM_EVAL_API_KEY` through your environment. The command sends only the
synthetic fixtures and their fictional company context to the configured endpoint.

The report shows proposal precision and recall, plus counts of false promotions,
missed promotions, and proposals to a different allowed folder than expected.
Precision and recall count any proposal for a shareable note as a positive;
folder correctness is scored separately. Provider errors and eligible fixtures
that were never sent to the model are excluded from precision and recall. Both
are reported separately and make a live run incomplete. Unreadable replies and
invalid folders can still count as missed proposals for shareable notes, but
are also reported separately and fail the run. Any decision mismatch also fails
this small regression set. Record the model version, configuration and repo
revision when comparing runs; this set is not an estimate of performance on
real employee notes.

To verify the harness without a model, use the same disposable database and run:

```sh
go test -count=1 -v -run '^TestDreamerPromotionEvalHarness$' ./internal/store
```

The harness check uses scripted HTTP responses with known mistakes. Its scores
verify the evaluator, not any model's quality.

If you started the example container, remove it with `docker stop cb-dreamer-eval`.
