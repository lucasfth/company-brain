# /// script
# requires-python = ">=3.12,<3.13"
# dependencies = ["huggingface-hub==1.3.0", "numpy==2.4.1", "onnxruntime==1.23.2", "tokenizers==0.22.2"]
# ///
"""Loopback-only embeddings adapter for the synthetic retrieval evaluation."""

import json
from http.server import BaseHTTPRequestHandler, HTTPServer

import numpy as np
import onnxruntime as ort
from huggingface_hub import hf_hub_download
from tokenizers import Tokenizer

MODEL = "Xenova/multilingual-e5-small"
REVISION = "761b726dd34fb83930e26aab4e9ac3899aa1fa78"


def model_file(name):
    return hf_hub_download(MODEL, name, revision=REVISION, token=False)


def main():
    tokenizer = Tokenizer.from_file(model_file("tokenizer.json"))
    tokenizer.enable_truncation(max_length=512)
    tokenizer.enable_padding(pad_id=1, pad_token="<pad>")
    options = ort.SessionOptions()
    options.intra_op_num_threads = 2
    session = ort.InferenceSession(
        model_file("onnx/model_quantized.onnx"), options, providers=["CPUExecutionProvider"]
    )
    fields = {inp.name for inp in session.get_inputs()}

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            if self.path != "/v1/embeddings":
                self.send_error(404)
                return
            try:
                size = int(self.headers.get("Content-Length", 0))
                if not 0 < size <= 65536:
                    raise ValueError("bad request length")
                request = json.loads(self.rfile.read(size))
                texts = request["input"]
                if request["model"] != MODEL or not isinstance(texts, list) or not (
                    0 < len(texts) <= 64 and all(isinstance(text, str) for text in texts)
                ):
                    raise ValueError("bad model or input")
            except (KeyError, TypeError, ValueError):
                self.send_error(400)
                return
            encodings = tokenizer.encode_batch(texts)
            ids = np.array([e.ids for e in encodings], dtype=np.int64)
            mask = np.array([e.attention_mask for e in encodings], dtype=np.int64)
            inputs = {"input_ids": ids, "attention_mask": mask, "token_type_ids": np.zeros_like(ids)}
            hidden = session.run(["last_hidden_state"], {k: inputs[k] for k in fields})[0]
            pooled = (hidden * mask[..., None]).sum(axis=1) / mask.sum(axis=1, keepdims=True)
            vectors = pooled / np.linalg.norm(pooled, axis=1, keepdims=True)
            body = json.dumps({"data": [
                {"index": i, "embedding": row.tolist()} for i, row in enumerate(vectors)
            ]}, allow_nan=False).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    with HTTPServer(("127.0.0.1", 48763), Handler) as server:
        print(f"Serving {MODEL}@{REVISION} on 127.0.0.1:48763", flush=True)
        server.serve_forever()


if __name__ == "__main__":
    main()
