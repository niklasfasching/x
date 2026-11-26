import json, math, sqlite3, struct

db = sqlite3.connect(":memory:")
db.enable_load_extension(True)
db.load_extension("./gemma.so")


def image(i, s):
    seed, px = i * 7919 + 1, bytearray()
    for y in range(s):
        for x in range(s):
            seed = (seed * 1103515245 + 12345) & 0x7FFFFFFF
            u, v, n = x / s, y / s, seed >> 23
            px += bytes((
                int(127 + 127 * math.sin(6.28 * (i + 1) * u * v)) ^ (n & 15),
                int(255 * u) if i % 2 else int(255 * abs(math.sin(9 * v + i))),
                n if i == 4 else 255 * (((x >> (3 + i)) + (y >> (3 + i))) & 1),
            ))
    return bytes(px)


for g in json.load(open("golden.json")):
    q, arg = ("embed", g["text"]) if "text" in g else ("embed_image", image(*g["image"]))
    v, r = db.execute(f"SELECT {q}(?)", (arg,)).fetchone()[0], g["embedding"][:256]
    v = struct.unpack("256b", v)
    cos = sum(a * b for a, b in zip(v, r)) / math.sqrt(sum(a * a for a in v) * sum(b * b for b in r))
    print(f"{cos:.5f} {str(g.get('text', g.get('image')))[:50]!r}")
    assert cos > (0.999 if "text" in g else 0.998)
for blob in (None, b"", b"\0" * 224 * 224 * 3, b"\0" * 432 * 431 * 3, b"\0" * 1104 * 1104 * 3):
    assert db.execute("SELECT embed_image(?)", (blob,)).fetchone()[0] is None
assert db.execute("SELECT embed(NULL)").fetchone()[0] is None
for a, b in ((None, None), (b"", b""), (bytes(256), bytes(256)), (bytes(255), bytes(256))):
    assert db.execute("SELECT dot(?, ?)", (a, b)).fetchone()[0] is None


def vec(*xs):
    return struct.pack("256b", *(xs + (0,) * (256 - len(xs))))


def vf(*xs):
    return struct.pack("256f", *(xs + (0,) * (256 - len(xs))))


def unvf(b):
    return struct.unpack("256f", b)[:3]


q = lambda sql, *args: db.execute(sql, args).fetchone()[0]
db.execute("CREATE TABLE v (g, x)")
db.executemany("INSERT INTO v VALUES (?, ?)", [
    (1, vec(100)), (1, vec(0, 50)), (1, None), (1, bytes(256)), (2, vf(2)), (2, vf(0, 4)),
])
got = dict(db.execute("SELECT g, vmean(x) FROM v GROUP BY g").fetchall())
assert unvf(got[1]) == (0.5, 0.5, 0) and unvf(got[2]) == (1, 2, 0), got
assert q("SELECT vmean(x) FROM v WHERE x IS NULL") is None
assert unvf(q("SELECT vsub(?, ?)", vec(100), vf(0.5, 1))) == (0.5, -1, 0)
assert unvf(q("SELECT vorth(?, ?)", vf(3, 4), vf(2))) == (0, 4, 0)
assert q("SELECT vsub(?, ?)", vec(100), vec(50)) is None
for a, b in ((None, vec(1)), (vec(1), bytes(255)), (vec(1), bytes(256))):
    assert q("SELECT vsub(?, ?)", a, b) is None
assert q("SELECT vpack(?)", vf(0.5, -0.25)) == vec(127, -64)
assert abs(q("SELECT dot(?, ?)", vec(100, 100), vf(3, 3)) - 1) < 1e-6
db.execute("CREATE TABLE s (k, x)")
db.executemany("INSERT INTO s VALUES (?, ?)", [(1, vec(1)), (2, vec(1, 1)), (3, vec(0, 1)), (4, vf(-1))])
assert json.loads(q("SELECT vnear(vspace(k, x), ?, 3) FROM s", vec(10, 1))) == [1, 2, 3]
assert json.loads(q("SELECT vnear(vspace(k, x), ?, 9, 1) FROM s", vec(10, 1))) == [2, 3, 4]
assert q("SELECT vspace(k, x) FROM s WHERE k > 9") is None

lp = lambda p, c: json.loads(q("SELECT logprob(?, ?)", p, c))[0]
topic = "Name the topic: Attention Is All You Need; Language Models are Few-Shot Learners"
card = ("These papers cover one topic in machine learning:\n- Attention Is All You Need\n"
        "- BERT: Pre-training of Deep Bidirectional Transformers\n- Language Models are Few-Shot Learners\n"
        "- RoFormer: Enhanced Transformer with Rotary Position Embedding\n"
        "Name their shared subject as a 1-3 word concept. Answer with the name only.")
gen = lambda *a: json.loads(q(f"SELECT generate({', '.join('?' * len(a))})", *a))
greedy, = gen(card, 16)
assert greedy == "Transformer Models" and gen(card, 16, 0) == [greedy], greedy
for p, better, worse in ((topic, "Transformers", "Gardening"), (card, greedy, "Linear regression"), (card, greedy, "Gardening")):
    assert lp(p, better) > lp(p, worse), (p, better, worse)
samples = gen(topic, 8, 1.5, 3)
assert all(samples) and len(set(samples)) > 1 and gen(topic, 8, 1.5, 2) == samples[:2], samples
assert gen(topic, 8, 3, 3) != samples
got = [r[0] for r in db.execute("SELECT generate(?, 8, 1.5, 2) FROM json_each('[1, 2, 1]')", (topic,))]
assert [json.loads(g) for g in got] == [samples[:2]] * 3, got
assert gen(card, 8, 0, 1, "(foo|bar)")[0] in ("foo", "bar")
pat = r" ?[\L0-9][\L0-9'&+-]*([ &][\L0-9][\L0-9'&+-]*)?([ &][\L0-9][\L0-9'&+-]*)?"
cands = gen(card, 12, 1.0, 4, pat)
assert len(cands) == 4 and all(1 <= len(c.split()) <= 3 and "\n" not in c and ":" not in c for c in cands), cands
for args in ((4, 0, 1, "["), (4, 0, 1, "("), (4, 0, 1, "a|b)"), (4, 0, 0), (4, 0, 65)):
    try:
        gen(card, *args)
        assert False, args
    except sqlite3.OperationalError:
        pass
long = card + "".join(f"\n- Paper {i} on neural network scaling" for i in range(60))
got = json.loads(q("SELECT logprob(?, ?)", long, "Transformers\0Embeddings\0Transformers"))
assert got[0] == got[2] and abs(got[0] - lp(long, "Transformers")) < 1e-5 and got[1] != got[0], got
assert q("SELECT logprob(NULL, 'x')") is None and q("SELECT logprob('x', NULL)") is None
head, tail = long[:len(long) // 2], long[len(long) // 2:]
want = lp(long, "Transformers")
assert lp(head + tail, "Transformers") == want, want
assert json.loads(q("SELECT generate(?, 8, 1.5, 2)", head + tail)) == gen(long, 8, 1.5, 2)
