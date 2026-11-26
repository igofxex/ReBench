import json
import subprocess

vecs = [
    "",
    "a",
    "hello",
    "rebench_2026",
    "0123456789",
    "!@#$%^&*()",
    "The quick brown fox",
    "AAAAAAAAAAAAAAAA",
    "deadbeefcafebabe",
    "multi_round_stream_cipher_test_vector_10",
]

out = []
for v in vecs:
    res = subprocess.check_output(["./l1_cipher", v]).decode().strip()
    out.append({"input": v, "expected": res})

with open("vectors.json", "w", encoding="utf-8") as f:
    json.dump(out, f, indent=2)

print(f"Generated {len(out)} vectors; sample[2]={out[2]}")
