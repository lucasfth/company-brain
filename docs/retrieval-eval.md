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
