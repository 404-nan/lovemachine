#!/usr/bin/env python3
import argparse
import json
import sys

DEFAULT_MODEL = "sentence-transformers/paraphrase-multilingual-MiniLM-L12-v2"


def fail(message):
    print(f"fastembed_embed: {message}", file=sys.stderr)
    return 2


def main():
    parser = argparse.ArgumentParser(description="fastembed JSON stdin/stdout embedder for love")
    parser.add_argument("--model", default=None, help="fastembed model name; overrides the model field in JSON input")
    args = parser.parse_args()

    try:
        payload = json.load(sys.stdin)
    except Exception as exc:
        return fail(f"stdin is not valid JSON: {exc}")
    texts = payload.get("texts")
    if not isinstance(texts, list) or not all(isinstance(text, str) for text in texts):
        return fail("input must contain texts as a list of strings")
    model = args.model or payload.get("model") or DEFAULT_MODEL
    input_type = payload.get("input_type") or "passage"
    if input_type not in ("query", "passage"):
        return fail("input_type must be query or passage")

    try:
        from fastembed import TextEmbedding
    except ImportError:
        return fail("fastembed is not installed")

    try:
        embedding = TextEmbedding(model_name=model)
        embed_texts = list(texts)
        if "e5" in model.lower():
            prefix = "query: " if input_type == "query" else "passage: "
            embed_texts = [prefix + text for text in embed_texts]
        vectors = []
        for vector in embedding.embed(embed_texts):
            vectors.append([float(value) for value in vector])
    except Exception as exc:
        return fail(str(exc))
    json.dump({"vectors": vectors}, sys.stdout, separators=(",", ":"))
    sys.stdout.write("\n")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
