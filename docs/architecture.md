# How Company Brain searches and curates notes

## Search: find the right note without crossing a permission boundary

Suppose a support engineer searches for `tilbagebetaling` (refund). A Danish note may match the word; an English refund runbook may only match by meaning. A sealed finance note could be the closest match and still must not appear unless the engineer has access.

1. **Keyword search** uses PostgreSQL full-text search over readable documents. This is useful for literal terms and identifiers.
2. **Vector search** embeds the query and looks for similar chunks. The [vector path](../internal/store/vectors.go) gets an approximate candidate set from pgvector's HNSW index, then applies tenant, current revision, folder, and read-scope filters in SQL. It widens the candidate set if too few distinct documents survive, then can search the readable set exactly. This avoids returning hidden candidates and helps recover relevant results when much of the corpus is outside the reader's scope.
3. **Hybrid search** combines the two ranked lists by document, not by comparing keyword scores to vector distances. In [reciprocal rank fusion](../internal/store/documents.go), each list adds `1 / (60 + rank)` using one-based ranks. A document at ranks 1 and 3 earns `1/61 + 1/63`; a document at rank 1 in only one list earns `1/61`. A list contributes nothing for a document it didn't return. If the vector call fails, hybrid can still return keyword results.

The [retrieval evaluation](retrieval-eval.md) runs all three modes through the real store. On five labelled synthetic queries, keyword scored **0.400 MRR@3 and recall@3**; vector-only and hybrid both scored **1.000** on both metrics. In every mode an administrator found the sealed note and a restricted reader did not. The test uses hand-coded concept embeddings, so it checks the search and permission logic, not the relevance or inference cost of a trained model. Hybrid did not beat vector-only here.

## Dreamer: suggest a shared note without publishing it

Suppose an employee writes a personal note with a reusable rollback procedure. The [promotion job](../internal/store/dream.go) considers eligible revisions after they have settled for at least an hour. It skips skills and checks the content before sending anything to the chat model. A private marker such as `<!-- dreamer: private -->` keeps the revision out of promotion inference. Credential-like text, recognizable verdict overrides, and notes longer than 8,000 Unicode code points are also skipped. Rejecting oversized notes avoids judging a prefix and then copying unseen text.

For eligible notes, the model receives the note and a list of allowed destination folders. It returns a standalone draft. The store validates the target and puts the draft in a private queue for the source owner. After the owner explicitly releases it, a different user with destination write permission can review the proposed text and path without gaining access to the original. Final approval atomically checks the source revision, creates the new page without overwriting an existing page, and records the decision. A model draft can still contain private information; the source owner reviews it before it becomes visible to anyone else.

The [promotion evaluation](dreamer-eval.md) checks what reached the model and which proposals the store actually recorded. Before standalone drafts were introduced, a pinned local Qwen model ran against 15 synthetic fixtures. That guarded run made **zero false proposals**, blocked **five** fixtures before inference, and still missed **two of five** useful notes. That is **100% precision (3/3)** and **60% recall (3/5)** on that fixture set. The test reports those misses as a failure. The original baseline used a different fixture set; this is evidence for the guards, not an improvement in the model itself.

Both linked evaluations include commands for a disposable database. Use synthetic data for reproduction; never point the tests at a company database.
