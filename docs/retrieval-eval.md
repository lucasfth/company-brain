# Retrieval evaluation

`TestSearchQualityEval` runs Company Brain's real `Store.Search` in keyword,
semantic (vector-only), and hybrid modes. It indexes six synthetic notes in
PostgreSQL with pgvector and runs five labelled queries as a restricted reader.
The queries cover exact terms, an incident ID, and Danish–English matches. A
separate check requires an administrator to find a sealed HR note and the
restricted reader not to see it, in all three modes.

Use the [disposable database instructions](dreamer-eval.md#run-it), then run:

```sh
go test -count=1 -v -run '^TestSearchQualityEval$' ./internal/store
```

This test drops and recreates the database's `public` schema. Never use a
company database. The test needs no model server or external service.

| Mode | MRR@3 | Recall@3 | Warm p95 (one local run) |
| --- | ---: | ---: | ---: |
| Keyword | 0.400 | 0.400 | 0.60 ms |
| Vector-only | 1.000 | 1.000 | 1.39 ms |
| Hybrid | 1.000 | 1.000 | 2.10 ms |

MRR is the mean reciprocal rank of the first relevant result; recall is the
mean fraction of relevant results found per query. Timings are the 95th
percentile over 100 warm calls per mode on an Apple M4 Pro with loopback
PostgreSQL 17 in Docker. The test rotates mode order and does not gate on
latency. Restricted results were absent in all three modes.

The concept embedder is a deterministic test double with hand-coded synonyms.
The cross-language examples exercise retrieval and fusion, not the quality of
a learned model. Hybrid matched, but did not beat, vector-only on this fixture.
These scores and timings do not predict production relevance or latency, and
do not include a real embedding model's inference cost.

## Local multilingual model

`TestSearchQualityModelEval` repeats the same queries and relevance labels with
the production OpenAI-compatible embedding client pointed at a local CPU
adapter. It uses [Xenova/multilingual-e5-small](https://huggingface.co/Xenova/multilingual-e5-small/tree/761b726dd34fb83930e26aab4e9ac3899aa1fa78)
at revision `761b726dd34fb83930e26aab4e9ac3899aa1fa78` (`model_quantized.onnx`),
with E5's `query: ` and `passage: ` prefixes, masked mean pooling, and L2
normalization. A check on the search audit records ensures that hybrid calls
did not silently run keyword-only.

Start the loopback adapter using [uv](https://docs.astral.sh/uv/). The first run
downloads the pinned public model; it does not send notes to Hugging Face.

```sh
uv run docs/eval/e5_server.py
```

In a second terminal, set up the same **disposable** database above and run:

```sh
CB_SEARCH_MODEL_EVAL=1 go test -count=1 -v -run '^TestSearchQualityModelEval$' ./internal/store
```

Stop the adapter with Ctrl-C when finished. No hosted inference or API key is
needed. Regular tests continue to use the concept embedder.

| Mode | MRR@3 | Recall@3 | Warm p95 (one local run) |
| --- | ---: | ---: | ---: |
| Keyword | 0.400 | 0.400 | 1.08 ms |
| Vector-only | 0.900 | 1.000 | 4.52 ms |
| Hybrid | 0.900 | 1.000 | 7.17 ms |

Measured on the same M4 Pro and loopback pgvector setup, with ONNX Runtime
1.23.2 using two intra-op CPU threads. The timed search calls include model
inference where applicable, but not indexing or model startup. Each mode
passed both sealed-folder controls. Vector-only and hybrid found all labelled
results in the top three, but hybrid did not improve ranking on this corpus.
Five short queries and six synthetic notes are not a production benchmark.
