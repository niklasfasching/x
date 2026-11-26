// https://huggingface.co/google/embeddinggemma-2
// https://github.com/ggml-org/llama.cpp/blob/master/src/models/gemma-embedding2.cpp
// https://github.com/ggml-org/llama.cpp/blob/master/tools/mtmd/models/gemma4v.cpp
// https://github.com/ikawrakow/ik_llama.cpp/blob/main/ggml/src/iqk/iqk_gemm_legacy_quants.cpp
#pragma GCC optimize("O3", "associative-math", "no-signed-zeros", "no-trapping-math", "no-math-errno")
#pragma GCC target("arch=x86-64-v3")
#include <sqlite3ext.h>
SQLITE_EXTENSION_INIT1
#include <fcntl.h>
#include <immintrin.h>
#include <limits.h>
#include <math.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/stat.h>
#include <sys/wait.h>
#include <unistd.h>

#define HF "https://huggingface.co/ggml-org/embeddinggemma-2-GGUF/resolve/6ea3e3a309d12a4779cfda98b8c19800d2d5da71/"
#define LM "https://huggingface.co/google/gemma-4-E2B-it-qat-mobile-transformers/resolve/dd693ff40353f057ca5f07e945ad867f4afbf2ec/"
#define LMARENA ((size_t)2 << 30)

enum {
    D = 512, FF = 2048, L = 24, H = 4, OUT = 256, T = 4096, B = 34,
    VD = 768, VFF = 3072, VL = 16, VH = 12, ARENA = 512 << 20,
    ED = 1536, EL = 35, ES = 15, EP = 256, LT = 32768, LV = 262144, KVW = 12 * 512 + 3 * 1024,
    BYTE = 238, END = 106, BATCH = 64, NS = 5 + EL * 17
};

typedef float V __attribute__((vector_size(OUT * sizeof(float)), aligned(4)));
typedef struct {
    const char *s;
    uint64_t n;
} Str;
typedef struct {
    uint32_t off, v;
} Entry;
typedef struct {
    Entry *e;
    uint64_t mask;
    const uint8_t *base;
} Map;
typedef struct {
    const uint8_t *p;
    const float *s;
    int k, m, bits;
    float si, so;
} W;
typedef struct {
    Map vocab, merges;
    const uint32_t *tok;
    W w[NS];
} Model;
typedef struct {
    char magic[8];
    uint64_t map[2][2], base[2], tok;
    W w[NS];
} Hdr;
typedef struct {
    const uint8_t *p, *sc;
    int k, m, bits, fmt, rot;
    float si, so, mul;
} Raw;

static struct {
    Model t, v, lm;
} m;
static const uint8_t *c;
static size_t size;

static Entry *slot(Map *t, Str k) {
    uint64_t h = 14695981039346656037ull;
    for (uint64_t i = 0; i < k.n; i++) {
        h = (h ^ (uint8_t)k.s[i]) * 1099511628211ull;
    }
    Entry *e = t->e + (h & t->mask);
    for (; e->off; e = t->e + ((e - t->e + 1) & t->mask)) {
        uint8_t n = t->base[e->off];
        if (n == k.n && !memcmp(t->base + e->off + 1, k.s, n)) {
            break;
        }
    }
    return e;
}

static int get(Map *t, Str k) {
    Entry *e = slot(t, k);
    return e->off ? (int)e->v : -1;
}

static Map mkmap(uint64_t n, const uint8_t *base) {
    uint64_t cap = 1;
    while (cap < n + n / 2) {
        cap <<= 1;
    }
    return (Map){calloc(cap, sizeof(Entry)), cap - 1, base};
}

static uint64_t u(int n) {
    uint64_t v = 0;
    memcpy(&v, c, n);
    c += n;
    return v;
}

static Str str(void) {
    uint64_t n = u(8);
    c += n;
    return (Str){(const char *)c - n, n};
}

static void skip(int t) {
    static const int sz[] = {1, 1, 2, 2, 4, 4, 4, 1, 0, 0, 8, 8, 8};
    if (t == 8) {
        str();
    } else if (t == 9) {
        int et = u(4);
        for (uint64_t n = u(8); n--;) {
            skip(et);
        }
    } else {
        c += sz[t];
    }
}

__attribute__((optimize("finite-math-only"))) static float quant(const float *x, int n, float m, int8_t *q) {
    float a = 0;
    for (int j = 0; j < n; j++) {
        a = fabsf(x[j]) > a ? fabsf(x[j]) : a;
    }
    float s = a ? m / a : 0;
    for (int j = 0; j < n; j++) {
        q[j] = (int8_t)rintf(x[j] * s);
    }
    return a / m;
}

static size_t qat(W w, int r, int c) {
    return ((size_t)(r / 8) * (w.k / 32) + c / 32) * 32 * w.bits + 32 * (c % 32 / 4 * w.bits / 8) + r % 8 * 4 + c % 4;
}

static int wq(W w, int r, int c) {
    return (w.p[qat(w, r, c)] >> (w.bits * (c % 32 / 4) % 8) & ((1 << w.bits) - 1)) - (1 << (w.bits - 1));
}

__attribute__((optimize("finite-math-only"))) static float had(float *x, int k) {
    for (int i = 0; i < k; i++) {
        if ((i * 2654435761u) >> 31) {
            x[i] = -x[i];
        }
    }
    int m = k % 3 == 0 ? k / 3 : k;
    if (m != k) {
        for (int i = 0; i < m; i++) {
            float a = x[i], b = x[i + m], c = x[i + 2 * m];
            x[i] = (2 * a + 2 * b - c) / 3, x[i + m] = (2 * a - b + 2 * c) / 3, x[i + 2 * m] = (-a + 2 * b + 2 * c) / 3;
        }
    }
    for (int off = 0; off < k; off += m) {
        for (int i = 0; i < m; i += 8) {
            __m256 a = _mm256_loadu_ps(x + off + i);
            a = _mm256_add_ps(_mm256_xor_ps(a, _mm256_setr_ps(0, -0.f, 0, -0.f, 0, -0.f, 0, -0.f)), _mm256_permute_ps(a, 0xb1));
            a = _mm256_add_ps(_mm256_xor_ps(a, _mm256_setr_ps(0, 0, -0.f, -0.f, 0, 0, -0.f, -0.f)), _mm256_permute_ps(a, 0x4e));
            a = _mm256_add_ps(_mm256_xor_ps(a, _mm256_setr_ps(0, 0, 0, 0, -0.f, -0.f, -0.f, -0.f)), _mm256_permute2f128_ps(a, a, 1));
            _mm256_storeu_ps(x + off + i, a);
        }
        for (int s = 8; s < m; s <<= 1) {
            for (int i = 0; i < m; i += 2 * s) {
                for (int j = 0; j < s; j++) {
                    float a = x[off + i + j], b = x[off + i + j + s];
                    x[off + i + j] = a + b, x[off + i + j + s] = a - b;
                }
            }
        }
    }
    return 1.f / sqrtf((float)m);
}

static float quant_row(const float *x, int k, int rot, int8_t *q) {
    float tmp[k], inv = 1;
    if (rot) {
        memcpy(tmp, x, sizeof tmp), inv = had(tmp, k), x = tmp;
    }
    return quant(x, k, 127, q) * inv;
}

static void pack_row8(const float *x, int rows, int cols, float *s, uint8_t *p, int rot) {
    int8_t q[cols];
    for (int r = 0; r < rows; r++) {
        s[r] = quant_row(x + (size_t)r * cols, cols, rot, q);
        for (int c = 0; c < cols; c++) {
            p[qat((W){0, 0, cols, rows, 8}, r, c)] = (uint8_t)(q[c] ^ 0x80);
        }
    }
}

static const uint8_t *mapfile(const char *path) {
    int fd = open(path, O_RDONLY);
    struct stat st;
    if (fd < 0 || fstat(fd, &st)) {
        return 0;
    }
    void *p = mmap(0, size = st.st_size, PROT_READ, MAP_PRIVATE, fd, 0);
    close(fd);
    return p == MAP_FAILED ? 0 : p;
}

static int commit_tmp(const char *tmp, const char *path, int ok) {
    if (ok && !rename(tmp, path)) {
        return 1;
    }
    unlink(tmp);
    return 0;
}

static void pad(FILE *f, int a) {
    static const char z[64];
    fwrite(z, 1, -ftell(f) & (a - 1), f);
}

static const uint8_t *tensor(const char *js, const uint8_t *base, const char *key, const char *sfx, uint64_t *shape) {
    char name[192];
    snprintf(name, sizeof name, "%s%s\"", key, sfx);
    const char *p = strstr(js, name);
    uint64_t off = 0;
    if (!p) {
        return 0;
    }
    shape[0] = shape[1] = 1;
    sscanf(strstr(p, "\"shape\":[") + 9, "%lu,%lu", shape, shape + 1);
    sscanf(strstr(p, "\"data_offsets\":[") + 16, "%lu", &off);
    return base + off;
}

static void parse_gguf(const uint8_t *data, FILE *f, Hdr *h, Raw *raw) {
    static const char *const gn[2][5] = {
        {"token_embd", "per_layer_model_proj", "per_layer_proj_norm", "output_norm", "output"},
        {"v.position_embd", "v.patch_embd", "mm.input_projection"},
    };
    static const char *const bn[2][17] = {
        {"attn_norm", "attn_q", "attn_k", "attn_v", "attn_q_norm", "attn_k_norm", "attn_output",
         "post_attention_norm", "ffn_norm", "ffn_up", "ffn_gate", "ffn_down", "post_ffw_norm",
         "inp_gate", "proj", "post_norm", "layer_output_scale"},
        {"ln1", "attn_q", "attn_k", "attn_v", "attn_q_norm", "attn_k_norm", "attn_out",
         "attn_post_norm", "ln2", "ffn_up", "ffn_gate", "ffn_down", "ffn_post_norm"},
    };
    c = data + 8;
    uint64_t nt = u(8), nk = u(8), n[2] = {0}, alen[2] = {0};
    const uint8_t *arr[2] = {0};
    while (nk--) {
        Str k = str();
        int t = u(4), i = !strncmp(k.s, "tokenizer.ggml.merges", k.n);
        if (t == 9 && (i || !strncmp(k.s, "tokenizer.ggml.tokens", k.n))) {
            c += 4, n[i] = u(8), arr[i] = c;
            for (uint64_t j = 0; j < n[i]; j++) {
                str();
            }
            alen[i] = c - arr[i];
        } else {
            skip(t);
        }
    }
    int vis = !n[0], layers = vis ? VL : L;
    struct {
        uint64_t k, m, t, off;
    } tbl[NS] = {0};
    while (nt--) {
        Str name = str();
        int nd = u(4);
        uint64_t k = u(8), rm = 1;
        for (int j = 1; j < nd; j++) {
            k *= rm, rm = u(8);
        }
        uint64_t type = u(4), off = u(8);
        char key[64] = {0};
        if (name.n < 7 || name.n >= sizeof key || memcmp(name.s + name.n - 7, ".weight", 7)) {
            continue;
        }
        memcpy(key, name.s, name.n - 7);
        int layer = -1, prefix = 0;
        sscanf(key, vis ? "v.blk.%d.%n" : "blk.%d.%n", &layer, &prefix);
        const char *const *names = layer < 0 ? gn[vis] : bn[vis];
        for (int j = 0; layer < layers && j < (layer < 0 ? 5 : 17) && names[j]; j++) {
            if (!strcmp(key + prefix, names[j])) {
                tbl[layer < 0 ? j : 5 + 17 * layer + j] = (typeof(*tbl)){k, rm, type, off};
            }
        }
    }
    const uint8_t *base = data + ((c - data + 31) & ~31);
    for (int i = 0; i < NS; i++) {
        if (tbl[i].k) {
            raw[i] = (Raw){base + tbl[i].off, 0, tbl[i].k, i == 4 ? OUT : tbl[i].m, tbl[i].t ? 8 : 0,
                           tbl[i].t == 8 ? 3 : tbl[i].t == 30 ? 4 : 0, vis || i != 0, 0, 0, 1};
        }
    }
    for (int k = 0; k < 2; k++) {
        if (!n[k]) {
            continue;
        }
        uint8_t *pool = malloc(alen[k] + n[k] + 4);
        uint32_t *tok = k ? 0 : calloc(LV, sizeof(uint32_t));
        size_t pos = 0;
        Map mp = mkmap(n[k], pool - 1);
        c = arr[k];
        for (uint64_t i = 0; i < n[k]; i++) {
            Str s = str();
            uint8_t *dst = pool + pos + 1;
            int len = 0;
            if (!k && i <= END) {
                len = 0;
            } else if (!k && i >= BYTE && i < BYTE + 256) {
                dst[len++] = (uint8_t)(i - BYTE);
            } else {
                for (uint64_t j = 0; j < s.n;) {
                    int sp = s.n - j >= 3 && !memcmp(s.s + j, "\xe2\x96\x81", 3);
                    dst[len++] = sp ? ' ' : k && s.s[j] == ' ' ? 0xff : (uint8_t)s.s[j], j += sp ? 3 : 1;
                }
                *slot(&mp, (Str){(const char *)dst, len}) = (Entry){pos + 1, i};
            }
            if (!k && i < LV) {
                tok[i] = pos + 1;
            }
            pool[pos] = len, pos += len + 1;
        }
        h->base[k] = ftell(f), fwrite(pool, 1, pos, f), pad(f, 8);
        h->map[k][0] = mp.mask, h->map[k][1] = ftell(f), fwrite(mp.e, sizeof(Entry), mp.mask + 1, f);
        if (!k) {
            h->tok = ftell(f), fwrite(tok, sizeof(uint32_t), LV, f), free(tok);
        }
        free(mp.e), free(pool);
    }
}

static char *parse_lm(const uint8_t *data, Raw *raw) {
    static const char *const gn[5] = {"embed_tokens", "per_layer_model_projection", "per_layer_projection_norm", "norm",
                                      "embed_tokens_per_layer"};
    static const char *const bn[17] = {
        "input_layernorm", "self_attn.q_proj", "self_attn.k_proj", "self_attn.v_proj", "self_attn.q_norm",
        "self_attn.k_norm", "self_attn.o_proj", "post_attention_layernorm", "pre_feedforward_layernorm", "mlp.up_proj",
        "mlp.gate_proj", "mlp.down_proj", "post_feedforward_layernorm", "per_layer_input_gate", "per_layer_projection",
        "post_per_layer_input_norm", "layer_scalar"};
    uint64_t hn, sh[2], ss[2];
    memcpy(&hn, data, 8);
    char *js = strndup((const char *)data + 8, hn), key[160];
    const uint8_t *base = data + 8 + hn;
    for (int i = 0; i < NS; i++) {
        int l = i < 5 ? -1 : (i - 5) / 17, j = (i - 5) % 17;
        if (l >= ES && (j == 2 || j == 3)) {
            continue;
        }
        l < 0 ? snprintf(key, sizeof key, "\"model.language_model.%s", gn[i])
              : snprintf(key, sizeof key, "\"model.language_model.layers.%d.%s", l, bn[j]);
        const uint8_t *p = tensor(js, base, key, ".weight", sh) ?: tensor(js, base, key, ".embedding_quantized", sh)
                                                                   ?: tensor(js, base, key, "", sh);
        const uint8_t *sc = tensor(js, base, key, ".weight_scale", ss) ?: tensor(js, base, key, ".embedding_scale", ss);
        if (!p) {
            continue;
        }
        int rm = sh[0],
            k = i == 4 ? EL * EP : j == 6 ? raw[i - 5].m : j == 11 ? raw[i - 1].m : j == 14 ? EP : ED;
        int bits = sc ? 8 * sh[1] / k : i == 1 ? 8 : 0;
        float si = 0, so = 0;
        const uint8_t *psi = tensor(js, base, key, ".input_activation_scale", ss);
        const uint8_t *pso = tensor(js, base, key, ".output_activation_scale", ss);
        if (psi) {
            memcpy(&si, psi, 4);
        }
        if (pso) {
            memcpy(&so, pso, 4);
        }
        raw[i] = (Raw){p, sc, bits ? k : rm * (int)sh[1], bits ? rm : 1, i == 4 ? 0 : bits,
                       i == 4 ? 2 : i == 1 ? 4 : sc ? 5 : 1, 0, si, so, 1};
    }
    return js;
}

static void emit_slot(FILE *f, W *w, const Raw *r) {
    pad(f, 64);
    *w = (W){(const uint8_t *)(uintptr_t)ftell(f), 0, r->k, r->m, r->bits, r->si, r->so};
    if (r->fmt == 0) {
        fwrite(r->p, 4, (size_t)r->k * r->m, f);
    } else if (r->fmt == 1) {
        float row[r->k];
        for (int t = 0; t < r->k; t++) {
            row[t] = (float)((const __bf16 *)r->p)[t];
        }
        fwrite(row, 4, r->k, f);
    } else if (r->fmt == 2) {
        fwrite(r->p, 1, (size_t)r->m * r->k / 2, f);
        w->s = (const float *)(uintptr_t)ftell(f), fwrite(r->sc, 4, (size_t)r->m * EL, f);
    } else if (r->fmt == 3 || r->fmt == 4) {
        float *ws = malloc(4 * r->m), *row = malloc(32 * r->k);
        uint8_t *g = malloc(8 * r->k);
        for (int r0 = 0; r0 < r->m; r0 += 8) {
            for (int t = 0; t < 8 * r->k; t++) {
                size_t at = (size_t)r0 * r->k + t;
                if (r->fmt == 3) {
                    _Float16 d;
                    memcpy(&d, r->p + at / 32 * B, 2);
                    row[t] = (float)d * ((const int8_t *)(r->p + at / 32 * B + 2))[at % 32];
                } else {
                    row[t] = (float)((const __bf16 *)r->p)[at] * r->mul;
                }
            }
            pack_row8(row, 8, r->k, ws + r0, g, r->rot);
            fwrite(g, 1, 8 * r->k, f);
        }
        w->s = (const float *)(uintptr_t)ftell(f), fwrite(ws, 4, r->m, f), free(ws), free(row), free(g);
    } else {
        int stride = r->k * r->bits / 8, n = r->k * r->bits;
        uint8_t *g = malloc(n);
        w->s = (const float *)(uintptr_t)ftell(f), fwrite(r->sc, 4, r->m, f), pad(f, 64);
        w->p = (const uint8_t *)(uintptr_t)ftell(f);
        for (int r0 = 0; r0 < r->m; r0 += 8) {
            memset(g, 0, n);
            for (int rr = 0; rr < 8; rr++) {
                for (int cc = 0; cc < r->k; cc++) {
                    int u = r->p[(size_t)(r0 + rr) * stride + cc * r->bits / 8] >> (cc * r->bits % 8) &
                            ((1 << r->bits) - 1);
                    u ^= (r->bits == 8) << 7;
                    g[qat((W){0, 0, r->k, 8, r->bits}, rr, cc)] |= u << (r->bits * (cc % 32 / 4) % 8);
                }
            }
            fwrite(g, 1, n, f);
        }
        free(g);
    }
}

static int convert(const uint8_t *data, const char *path) {
    char tmp[4128];
    snprintf(tmp, sizeof tmp, "%s.%d.tmp", path, getpid());
    FILE *f = fopen(tmp, "wb");
    static Hdr h;
    static Raw raw[NS];
    h = (Hdr){"GEMMA9"}, memset(raw, 0, sizeof raw);
    if (!f) {
        return 0;
    }
    fwrite(&h, sizeof h, 1, f);
    char *js = memcmp(data, "GGUF", 4) ? parse_lm(data, raw) : (parse_gguf(data, f, &h, raw), (char *)0);
    for (int i = 0; i < NS; i++) {
        if (raw[i].p) {
            emit_slot(f, &h.w[i], &raw[i]);
        }
    }
    free(js), pad(f, 64);
    int ok = !ferror(f) && !fseek(f, 0, SEEK_SET) && fwrite(&h, sizeof h, 1, f) == 1;
    return commit_tmp(tmp, path, !fclose(f) && ok);
}

static int fetch(const char *path, const char *url) {
    char tmp[4128];
    snprintf(tmp, sizeof tmp, "%s.%d.tmp", path, getpid());
    pid_t pid = fork();
    if (!pid) {
        execlp("curl", "curl", "-q", "-sSfL", "--proto", "=https",
               "--proto-redir", "=https", "-o", tmp, url, (char *)0);
        _exit(127);
    }
    int st = 0;
    return commit_tmp(tmp, path, pid > 0 && waitpid(pid, &st, 0) == pid && WIFEXITED(st) && !WEXITSTATUS(st));
}

static int open_model(Model *mo, const char *ext, const char *url) {
    char path[4100];
    const char *p = getenv("GEMMA_MODEL"), *home = getenv("HOME");
    if (p && *p) {
        snprintf(path, sizeof path, "%s%s", p, ext);
    } else if (home && *home) {
        snprintf(path, sizeof path, "%s/.cache", home), mkdir(path, 0755);
        snprintf(path, sizeof path, "%s/.cache/gemma.model%s", home, ext);
    } else {
        snprintf(path, sizeof path, "gemma.model%s", ext);
    }
    const uint8_t *data = mapfile(path);
    if (!data || size < 9 || (memcmp(data, "GGUF", 4) && memcmp(data, "GEMMA9", 7) && data[8] != '{')) {
        if (data) {
            munmap((void *)data, size);
        }
        data = fetch(path, url) ? mapfile(path) : 0;
    }
    if (data && size >= 8 && memcmp(data, "GEMMA9", 7)) {
        int ok = convert(data, path);
        munmap((void *)data, size);
        data = ok ? mapfile(path) : 0;
    }
    if (!data || size < 8 || memcmp(data, "GEMMA9", 7)) {
        return 0;
    }
    const Hdr *h = (const Hdr *)data;
    mo->vocab = (Map){(Entry *)(data + h->map[0][1]), h->map[0][0], data + h->base[0] - 1};
    mo->merges = (Map){(Entry *)(data + h->map[1][1]), h->map[1][0], data + h->base[1] - 1};
    mo->tok = (const uint32_t *)(data + h->tok);
    for (int i = 0; i < NS; i++) {
        W v = h->w[i];
        v.p = v.p ? data + (uintptr_t)v.p : 0;
        v.s = v.s ? (const float *)(data + (uintptr_t)v.s) : 0;
        mo->w[i] = v;
    }
    return 1;
}

static Str tok_span(int id) {
    const uint8_t *p = m.t.vocab.base + m.t.tok[id];
    return (Str){(const char *)p + 1, *p};
}

static int rank(const char *s, const int *o, int i, int n) {
    char k[256];
    if (i + 1 >= n || o[i + 2] - o[i] + 1 > (int)sizeof k) {
        return INT_MAX;
    }
    int l1 = o[i + 1] - o[i], l2 = o[i + 2] - o[i + 1];
    memcpy(k, s + o[i], l1), k[l1] = (char)0xff, memcpy(k + l1 + 1, s + o[i + 1], l2);
    int r = get(&m.t.merges, (Str){k, l1 + l2 + 1});
    return r < 0 ? INT_MAX : r;
}

static int tokenize(const char *s, size_t sn, int *ids, int cap) {
    int *o = malloc(sizeof(int) * 2 * (sn + 1)), *r = o + sn + 1, n = 0, tn = 0;
    for (size_t i = 0; i < sn; i++) {
        if (!i || ((uint8_t)s[i] & 0xc0) != 0x80) {
            o[n++] = i;
        }
    }
    o[n] = sn;
    for (int i = 0; i < n; i++) {
        r[i] = rank(s, o, i, n);
    }
    for (;;) {
        int a = 0;
        for (int i = 1; i < n; i++) {
            a = r[i] < r[a] ? i : a;
        }
        if (!n || r[a] == INT_MAX) {
            break;
        }
        n--;
        memmove(o + a + 1, o + a + 2, (n - a) * sizeof(int));
        memmove(r + a + 1, r + a + 2, (n - a - 1) * sizeof(int));
        r[a] = rank(s, o, a, n);
        if (a > 0) {
            r[a - 1] = rank(s, o, a - 1, n);
        }
    }
    for (int i = 0; i < n && tn < cap; i++) {
        int ln = o[i + 1] - o[i], id = get(&m.t.vocab, (Str){s + o[i], ln});
        if (id >= 0) {
            ids[tn++] = id;
        } else {
            for (int j = 0; j < ln && tn < cap; j++) {
                ids[tn++] = BYTE + (uint8_t)s[o[i] + j];
            }
        }
    }
    free(o);
    return tn;
}

static int framed(const char *s, int *ids) {
    int n = tokenize(s, strnlen(s, T), ids + 1, T - 2);
    ids[0] = 2, ids[n + 1] = 1;
    return n + 2;
}

static void rms(float *y, const float *x, int n, W w) {
    const float *wp = (const float *)w.p;
    for (int t = 0; t < n; t++, x += w.k, y += w.k) {
        float ss = 0;
        for (int j = 0; j < w.k; j++) {
            ss += x[j] * x[j];
        }
        float s = 1 / sqrtf(ss / w.k + 1e-6f);
        for (int j = 0; j < w.k; j++) {
            y[j] = x[j] * (wp ? s * wp[j] : s);
        }
    }
}

static float fexp(float x) {
    float t = x * 1.442695041f;
    t = t < -126 ? -126 : t > 127 ? 127 : t;
    float i = rintf(t), f = (t - i) * 0.6931472f;
    float p = 1 + f * (1 + f * (0.5f + f * (1 / 6.f + f * (1 / 24.f + f * (1 / 120.f + f / 720)))));
    int32_t e = ((int32_t)i + 127) << 23;
    float s;
    memcpy(&s, &e, 4);
    return p * s;
}

static float gelu(float x) { return x / (1 + fexp(-1.5957691216f * (x + 0.044715f * x * x * x))); }
static float softcap(float x) { return 30 - 60 / (1 + fexp(x * (1.f / 15))); }

#define MQ_DEF(NAME, ATTR, R, STEP, IS_VNNI)                                                                           \
    ATTR __attribute__((always_inline)) static inline void NAME##_b(W w, const int8_t *xq, const int *sx,              \
                                                                    const float *sc, int n, float *y, int bits) {      \
        int nb = w.k / 32, bb = 32 * bits;                                                                             \
        __m256i mask = _mm256_set1_epi8((1 << bits) - 1), ones = _mm256_set1_epi16(1), sgn = _mm256_set1_epi8(-128);   \
        n = (n + STEP - 1) & -STEP;                                                                                    \
        for (int tt = 0; tt < n; tt += 64) {                                                                           \
            int end = tt + 64 < n ? tt + 64 : n;                                                                       \
            for (int r = 0; r < w.m; r += 8 * R) {                                                                     \
                const uint8_t *g[R];                                                                                   \
                for (int i = 0; i < R; i++) {                                                                          \
                    g[i] = w.p + (size_t)(r / 8 + (r + 8 * i < w.m ? i : 0)) * nb * bb;                                \
                }                                                                                                      \
                for (int t = tt; t < end; t += STEP) {                                                                 \
                    __m256i acc[R][STEP] = {0};                                                                        \
                    for (int b = 0; b < nb; b++) {                                                                     \
                        __m256i s16[R][STEP] = {0};                                                                    \
                        for (int k = 0; k < 8; k++) {                                                                  \
                            __m256i wk[R];                                                                             \
                            for (int i = 0; i < R; i++) {                                                              \
                                __m256i u = _mm256_loadu_si256((const __m256i *)(g[i] + b * bb + k * bits / 8 * 32));  \
                                wk[i] = bits == 8 ? u : _mm256_and_si256(_mm256_srli_epi16(u, bits * k % 8), mask);    \
                            }                                                                                          \
                            for (int j = 0; j < STEP; j++) {                                                           \
                                int32_t v;                                                                             \
                                memcpy(&v, xq + (size_t)(t + j) * w.k + 32 * b + 4 * k, 4);                            \
                                __m256i vv = _mm256_set1_epi32(v);                                                     \
                                for (int i = 0; i < R; i++) {                                                          \
                                    if (IS_VNNI) {                                                                     \
                                        acc[i][j] = _mm256_dpbusd_epi32(acc[i][j], wk[i], vv);                         \
                                    } else if (bits == 8) {                                                            \
                                        __m256i ws = _mm256_xor_si256(wk[i], sgn);                                     \
                                        __m256i p = _mm256_maddubs_epi16(_mm256_abs_epi8(ws), _mm256_sign_epi8(vv, ws)); \
                                        acc[i][j] = _mm256_add_epi32(acc[i][j], _mm256_madd_epi16(p, ones));           \
                                    } else {                                                                           \
                                        s16[i][j] = _mm256_add_epi16(s16[i][j], _mm256_maddubs_epi16(wk[i], vv));      \
                                    }                                                                                  \
                                }                                                                                      \
                            }                                                                                          \
                        }                                                                                              \
                        for (int i = 0; !IS_VNNI && bits < 8 && i < R; i++) {                                          \
                            for (int j = 0; j < STEP; j++) {                                                           \
                                acc[i][j] = _mm256_add_epi32(acc[i][j], _mm256_madd_epi16(s16[i][j], ones));           \
                            }                                                                                          \
                        }                                                                                              \
                    }                                                                                                  \
                    for (int i = 0; i < R; i++) {                                                                      \
                        __m256 ws = _mm256_loadu_ps(w.s + (r + 8 * i < w.m ? r + 8 * i : r)),                          \
                               so = _mm256_set1_ps(w.so);                                                              \
                        for (int j = 0; r + 8 * i < w.m && j < STEP; j++) {                                            \
                            __m256i d = !IS_VNNI && bits == 8                                                          \
                                            ? acc[i][j]                                                                \
                                            : _mm256_sub_epi32(acc[i][j], _mm256_set1_epi32(sx[t + j] << (bits - 1))); \
                            __m256 o = _mm256_mul_ps(_mm256_cvtepi32_ps(d), _mm256_mul_ps(ws, _mm256_set1_ps(sc[t + j]))); \
                            if (w.so) {                                                                                \
                                o = _mm256_round_ps(_mm256_div_ps(o, so), _MM_FROUND_TO_NEAREST_INT);                  \
                                o = _mm256_max_ps(_mm256_set1_ps(-128), _mm256_min_ps(o, _mm256_set1_ps(127)));        \
                                o = _mm256_mul_ps(o, so);                                                              \
                            }                                                                                          \
                            _mm256_storeu_ps(y + (t + j) * w.m + r + 8 * i, o);                                        \
                        }                                                                                              \
                    }                                                                                                  \
                }                                                                                                      \
            }                                                                                                          \
        }                                                                                                              \
    }                                                                                                                  \
    ATTR static void NAME(W w, const int8_t *xq, const int *sx, const float *sc, int n, float *y) {                    \
        w.bits == 2   ? NAME##_b(w, xq, sx, sc, n, y, 2)                                                               \
        : w.bits == 4 ? NAME##_b(w, xq, sx, sc, n, y, 4)                                                               \
                      : NAME##_b(w, xq, sx, sc, n, y, 8);                                                              \
    }

MQ_DEF(mq_avx2, , 2, 4, 0)
MQ_DEF(mq_vnni, __attribute__((target("avx512vl,avx512vnni"))), 2, 4, 1)
MQ_DEF(mq_vnni8, __attribute__((target("avx512vl,avx512vnni"))), 3, 4, 1)
MQ_DEF(mvq_avx2, , 4, 1, 0)
MQ_DEF(mvq_vnni, __attribute__((target("avx512vl,avx512vnni"))), 4, 1, 1)

static int vnni(void) { return __builtin_cpu_supports("avx512vnni") && __builtin_cpu_supports("avx512vl"); }

static void mq(W w, const int8_t *q, const int *sx, const float *sc, int n, float *y) {
    (n == 1 ? (vnni() ? mvq_vnni : mvq_avx2) : (vnni() ? (w.bits == 8 ? mq_vnni8 : mq_vnni) : mq_avx2))(w, q, sx, sc, n, y);
}

typedef struct {
    int8_t *q;
    int *sx;
    float *sc;
} QRows;

static QRows prepare(W w, const float *x, int n, void *xq) {
    int n4 = n == 1 ? n : (n + 3) & ~3, rot = w.bits == 8 && w.si == 0, *sx = xq;
    float *sc = (float *)(sx + n4), si = w.si < 0 ? 0 : w.si;
    int8_t *q = (int8_t *)(sc + n4);
    for (int t = 0; t < n4; t++, x += w.k) {
        int8_t *qt = q + (size_t)t * w.k;
        if (t >= n) {
            sc[t] = 1, sx[t] = 0, memset(qt, 0, w.k);
            continue;
        }
        int sum = 0;
        if (si) {
            float is = 1.f / si, lo = w.bits == 8 ? -127 : -128;
            sc[t] = si;
            for (int j = 0; j < w.k; j++) {
                float v = rintf(x[j] * is);
                sum += qt[j] = v < lo ? lo : v > 127 ? 127 : v;
            }
        } else {
            sc[t] = quant_row(x, w.k, rot, qt);
            for (int j = 0; j < w.k; j++) {
                sum += qt[j];
            }
        }
        sx[t] = sum;
    }
    return (QRows){q, sx, sc};
}

static void lin(W w, const float *x, int n, float *y, void *xq) {
    QRows r = prepare(w, x, n, xq);
    mq(w, r.q, r.sx, r.sc, n, y);
}

static void add_rms(float *x, float *h, int n, W w, float s) {
    rms(h, h, n, w);
    for (int i = 0; i < n * w.k; i++) {
        x[i] = (x[i] + h[i]) * s;
    }
}

static void rope(float *x, int n, int h, int d, int np, const int *pos, float base, int rot) {
    int m = np ? 16 : d / 2;
    float freq[256];
    for (int j = 0; j < m; j++) {
        freq[j] = j < rot ? powf(base, -(float)j / m) : 0;
    }
    for (int ax = 0; ax < (np ? 2 : 1); ax++) {
        for (int t = 0; t < n; t++) {
            float p = np ? (ax ? t / np : t % np) : (pos ? pos[t] : t);
            for (int j = 0; j < m; j++) {
                float cs = cosf(p * freq[j]), sn = sinf(p * freq[j]);
                for (int i = 0; i < h; i++) {
                    float *v = x + (t * h + i) * d + ax * 2 * m, a = v[j], b = v[j + m];
                    v[j] = a * cs - b * sn, v[j + m] = a * sn + b * cs;
                }
            }
        }
    }
}

__attribute__((optimize("finite-math-only"))) static float vmax(const float *s, int n) {
    float m = s[0];
    for (int i = 1; i < n; i++) {
        m = s[i] > m ? s[i] : m;
    }
    return m;
}

static void softmax(float *s, int n) {
    float max = vmax(s, n), sum = 0;
    for (int i = 0; i < n; i++) {
        sum += s[i] = fexp(s[i] - max);
    }
    for (int i = 0; i < n; i++) {
        s[i] /= sum;
    }
}

static void copy_head(float *dst, const float *src, int n, int hd, int ds, int ss) {
    for (int t = 0; t < n; t++) {
        memcpy(dst + (size_t)t * ds, src + (size_t)t * ss, hd * sizeof(float));
    }
}

static void *push(uint8_t **a, size_t n) {
    void *p = *a;
    *a += (n + 63) & ~(size_t)63;
    return p;
}

static uint8_t *arena(size_t n) {
    return mmap(0, n, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_NORESERVE, -1, 0);
}

static void attend(float *q, const float *k, const float *v, int n, int hd, int nq, int kvh, int win, uint8_t *a) {
    int n4 = (n + 3) & ~3, nk = (n + 31) & ~31;
    float *x = push(&a, sizeof(float) * nk * hd), *scores = push(&a, sizeof(float) * n4 * nk);
    float *ks = push(&a, sizeof(float) * nk), *vs = push(&a, sizeof(float) * hd);
    uint8_t *kp = push(&a, (size_t)nk * hd), *vp = push(&a, (size_t)nk * hd);
    uint8_t *xq = push(&a, (size_t)n4 * ((nk > hd ? nk : hd) + 8));
    for (int kh = 0; kh < kvh; kh++) {
        memset(x, 0, (size_t)nk * hd * sizeof(float));
        copy_head(x, k + kh * hd, n, hd, hd, kvh * hd);
        pack_row8(x, nk, hd, ks, kp, 0);
        for (int j = 0; j < hd; j++) {
            for (int t = 0; t < n; t++) {
                x[(size_t)j * nk + t] = v[((size_t)t * kvh + kh) * hd + j];
            }
            memset(x + (size_t)j * nk + n, 0, (nk - n) * sizeof(float));
        }
        pack_row8(x, hd, nk, vs, vp, 0);
        for (int h = kh * nq / kvh; h < (kh + 1) * nq / kvh; h++) {
            memset(x, 0, (size_t)n4 * hd * sizeof(float));
            copy_head(x, q + h * hd, n, hd, hd, nq * hd);
            lin((W){kp, ks, hd, nk, 8, -1, 0}, x, n, scores, xq);
            for (int t = 0; t < n; t++) {
                int lo = win && t > win ? t - win : 0, hi = win && t + win + 1 < n ? t + win + 1 : n;
                float *s = scores + (size_t)t * nk;
                softmax(s + lo, hi - lo);
                memset(s, 0, lo * sizeof(float));
                memset(s + hi, 0, (nk - hi) * sizeof(float));
            }
            lin((W){vp, vs, nk, hd, 8, -1, 0}, scores, n, x, xq);
            copy_head(q + h * hd, x, n, hd, nq * hd, hd);
        }
    }
}

typedef struct {
    float *ring, *tail;
    int pfx, stride, hd, shared;
    const int *pos;
    const uint64_t *anc;
} Kv;

static const float *kv_row(const Kv *kv, int i, int p0, int np, const int *ti) {
    if (kv->anc) {
        return i < np ? kv->ring + (size_t)(p0 + i) * 2 * kv->hd : kv->tail + (size_t)ti[i - np] * 2 * kv->hd;
    }
    int p = p0 + i;
    return p >= kv->pfx ? kv->tail + (size_t)(p - kv->pfx) * 2 * kv->hd : kv->ring + (size_t)p * 2 * kv->hd;
}

static void causal(float *q, const float *k, const float *v, const Kv *kv, int t, int cap, int nh, float *s) {
    int hd = kv->hd, pos = kv->pos[t], lo = pos >= cap ? pos + 1 - cap : 0;
    int p0 = lo < kv->pfx ? lo : kv->pfx, np = kv->pfx - p0, len = kv->anc ? np : pos + 1 - lo, ti[BATCH];
    if (!kv->shared) {
        float *dst = kv->anc ? kv->tail + (size_t)t * 2 * hd
                   : pos >= kv->pfx ? kv->tail + (size_t)(pos - kv->pfx) * 2 * hd
                                    : kv->ring + (size_t)pos * 2 * hd;
        memcpy(dst, k, hd * sizeof(float)), memcpy(dst + hd, v, hd * sizeof(float));
    }
    for (uint64_t b = kv->anc ? kv->anc[t] : 0; b; b &= b - 1) {
        int i = __builtin_ctzll(b);
        if (kv->pos[i] >= lo) {
            ti[len - np] = i, len++;
        }
    }
    int r0 = kv->anc ? p0 : lo;
    for (int i = 0; i < len; i++) {
        const float *key = kv_row(kv, i, r0, np, ti);
        for (int h = 0; h < nh; h++) {
            float dot = 0;
            for (int j = 0; j < hd; j++) {
                dot += q[h * hd + j] * key[j];
            }
            s[h * len + i] = dot;
        }
    }
    for (int h = 0; h < nh; h++) {
        softmax(s + h * len, len);
    }
    memset(q, 0, nh * hd * sizeof(float));
    for (int i = 0; i < len; i++) {
        const float *val = kv_row(kv, i, r0, np, ti) + hd;
        for (int h = 0; h < nh; h++) {
            for (int j = 0; j < hd; j++) {
                q[h * hd + j] += s[h * len + i] * val[j];
            }
        }
    }
}

static void layer(const W *b, float *x, int n, int win, int np, uint8_t *a, const Kv *kv, const float *pl) {
    int n4 = n == 1 ? n : (n + 3) & ~3;
    int d = b[0].k, ff = b[9].m, hd = b[4].k, nh = b[1].m / hd, kvh = b[2].m / hd;
    float *h = push(&a, sizeof(float) * n4 * d), *q = push(&a, sizeof(float) * n4 * b[1].m);
    float *k = push(&a, sizeof(float) * n4 * b[2].m), *v = push(&a, sizeof(float) * n4 * b[2].m);
    float *up = push(&a, sizeof(float) * n4 * ff), *g = push(&a, sizeof(float) * n4 * ff);
    uint8_t *xq = push(&a, (size_t)n4 * (ff + 8));
    float base = np ? 100.f : hd == 512 ? 1e6f : 1e4f;
    int rot = kv && hd == 512 ? hd / 8 : hd / 2;
    const int *pos = kv ? kv->pos : 0;
    rms(h, x, n, b[0]);
    lin(b[1], h, n, q, xq);
    rms(q, q, n * nh, b[4]);
    rope(q, n, nh, hd, np, pos, base, rot);
    if (!kv || !kv->shared) {
        lin(b[2], h, n, k, xq), lin(b[3], h, n, v, xq);
        rms(k, k, n * kvh, b[5]), rms(v, v, n * kvh, (W){0, 0, hd, 0});
        rope(k, n, kvh, hd, np, pos, base, rot);
    }
    if (kv) {
        float *s = push(&a, sizeof(float) * nh * LT);
        for (int t = 0; t < n; t++) {
            Kv r = *kv;
            if (kv->stride) {
                r.tail += (size_t)t * kv->stride;
            }
            causal(q + t * nh * hd, k + t * hd, v + t * hd, &r, t, win, nh, s);
        }
    } else {
        attend(q, k, v, n, hd, nh, kvh, win, a);
    }
    lin(b[6], q, n, h, xq);
    add_rms(x, h, n, b[7], 1);
    rms(h, x, n, b[8]);
    lin(b[9], h, n, up, xq), lin(b[10], h, n, g, xq);
    for (int i = 0; i < n * ff; i++) {
        g[i] = gelu(g[i]) * up[i];
    }
    lin(b[11], g, n, h, xq);
    add_rms(x, h, n, b[12], 1);
    if (pl) {
        lin(b[13], x, n, h, xq);
        for (int i = 0; i < n * b[13].m; i++) {
            h[i] = gelu(h[i]) * pl[i];
        }
        lin(b[14], h, n, q, xq);
        add_rms(x, q, n, b[15], *(const float *)b[16].p);
    }
}

static void lookup(W w, int id, float *x) {
    for (int j = 0; j < w.k; j++) {
        x[j] = (w.bits == 8 ? (int8_t)(w.p[qat(w, id, j)] ^ 0x80) : wq(w, id, j)) * w.s[id] * sqrtf(w.k);
    }
}

static void embed(float *x, int n, int tok, float *out, uint8_t *a) {
    int n4 = (n + 3) & ~3;
    float *k = push(&a, sizeof(float) * n4 * D), *h = push(&a, sizeof(float) * 4 * D);
    float *o = push(&a, sizeof(float) * (n4 < 4 ? 4 : n4) * OUT);
    uint8_t *xq = push(&a, (size_t)n4 * (D + 8));
    QRows x0 = prepare(m.t.w[1], x, n, push(&a, (size_t)n4 * (D + 8)));
    W w1 = m.t.w[1];
    for (int l = 0; l < L; l++) {
        mq((W){w1.p + (size_t)l * D * D, w1.s + l * D, D, D, 8}, x0.q, x0.sx, x0.sc, n, k);
        rms(k, k, n, m.t.w[2]);
        layer(m.t.w + 5 + 17 * l, x, n, l % 6 == 5 ? 0 : 512, 0, a, 0, k);
    }
    rms(x, x, n, m.t.w[3]);
    if (tok) {
        lin(m.t.w[4], x, n, o, xq);
        memcpy(out, o, sizeof(float) * n * OUT);
    } else {
        memset(h, 0, 4 * D * sizeof(float));
        for (int i = 0; i < n * D; i++) {
            h[i % D] += x[i] / n;
        }
        lin(m.t.w[4], h, 1, o, xq);
        memcpy(out, o, sizeof(float) * OUT);
    }
}

static void vit(const uint8_t *rgb, int s, float *out, uint8_t *a) {
    int np = s / 16, n = np * np, n4 = (n + 3) & ~3, no = np / 3;
    float *x = push(&a, sizeof(float) * n4 * VD), *h = push(&a, sizeof(float) * n4 * VD);
    uint8_t *xq = push(&a, (size_t)n4 * (VD + 8));
    const float *px = (const float *)m.v.w[0].p, *py = px + m.v.w[0].k, *pw = (const float *)m.v.w[1].p;
    for (int t = 0; t < n; t++) {
        for (int j = 0; j < VD; j++) {
            h[t * VD + j] = rgb[((t / np * 16 + j / 16 % 16) * s + t % np * 16 + j % 16) * 3 + j / 256] / 127.5f - 1;
        }
        for (int j = 0; j < VD; j++) {
            float s = px[t % np * VD + j] + py[t / np * VD + j];
            for (int i = 0; i < VD; i++) {
                s += pw[j * VD + i] * h[t * VD + i];
            }
            x[t * VD + j] = s;
        }
    }
    for (int l = 0; l < VL; l++) {
        layer(m.v.w + 5 + 17 * l, x, n, 0, np, a, 0, 0);
    }
    memset(h, 0, sizeof(float) * n4 * VD);
    for (int i = 0; i < n * VD; i++) {
        h[((i / VD) / np / 3 * no + (i / VD) % np / 3) * VD + i % VD] += x[i];
    }
    rms(h, h, no * no, (W){0, 0, VD, 0});
    lin(m.v.w[2], h, no * no, out, xq);
}

typedef struct {
    V s;
    int n;
} Mean;
typedef struct {
    sqlite3_int64 key;
    float inv;
    int8_t v[OUT];
} Row;

static inline int dot8(const int8_t *a, const int8_t *b) {
    __m256i s = _mm256_setzero_si256();
    for (int i = 0; i < OUT; i += 16) {
        __m256i va = _mm256_cvtepi8_epi16(_mm_loadu_si128((const __m128i *)(a + i)));
        __m256i vb = _mm256_cvtepi8_epi16(_mm_loadu_si128((const __m128i *)(b + i)));
        s = _mm256_add_epi32(s, _mm256_madd_epi16(va, vb));
    }
    __m128i h = _mm_add_epi32(_mm256_castsi256_si128(s), _mm256_extracti128_si256(s, 1));
    h = _mm_hadd_epi32(h, h);
    return _mm_cvtsi128_si32(_mm_hadd_epi32(h, h));
}

static double dotv(const V *a, const V *b) {
    double s = 0;
    for (int i = 0; i < OUT; i++) {
        s += (*a)[i] * (*b)[i];
    }
    return s;
}

static V vec(sqlite3_value *v) {
    const void *p = sqlite3_value_blob(v);
    int n = sqlite3_value_bytes(v);
    V x = {0};
    if (n == sizeof(V)) {
        memcpy(&x, p, n);
    } else if (n == OUT) {
        int aa = dot8(p, p);
        float s = aa ? 1 / sqrtf(aa) : 0;
        for (int i = 0; i < OUT; i++) {
            x[i] = ((const int8_t *)p)[i] * s;
        }
    }
    return x;
}

static void result(sqlite3_context *ctx, const V *x) {
    if (dotv(x, x) > 0) {
        sqlite3_result_blob(ctx, x, sizeof(V), SQLITE_TRANSIENT);
    }
}

static int q8(sqlite3_value *v, int8_t *o) {
    if (sqlite3_value_bytes(v) == OUT) {
        memcpy(o, sqlite3_value_blob(v), OUT);
        return dot8(o, o);
    }
    V x = vec(v);
    return quant((const float *)&x, OUT, 127, o) ? dot8(o, o) : 0;
}

static void dot_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    V a = vec(argv[0]), b = vec(argv[1]);
    double d = dotv(&a, &a) * dotv(&b, &b);
    if (d) {
        sqlite3_result_double(ctx, dotv(&a, &b) / sqrt(d));
    }
}

static void vmean_step(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    Mean *m = sqlite3_aggregate_context(ctx, sizeof(Mean));
    V x = vec(argv[0]);
    if (m && dotv(&x, &x)) {
        m->s += x, m->n++;
    }
}

static void vmean_final(sqlite3_context *ctx) {
    Mean *m = sqlite3_aggregate_context(ctx, 0);
    if (m && m->n) {
        m->s /= (float)m->n;
        result(ctx, &m->s);
    }
}

static void vbin_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    V a = vec(argv[0]), b = vec(argv[1]);
    if (dotv(&a, &a) && dotv(&b, &b)) {
        a -= (sqlite3_user_data(ctx) ? (float)(dotv(&a, &b) / dotv(&b, &b)) : 1.f) * b;
        result(ctx, &a);
    }
}

static void vpack_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    int8_t o[OUT];
    if (q8(argv[0], o)) {
        sqlite3_result_blob(ctx, o, OUT, SQLITE_TRANSIENT);
    }
}

static void vspace_step(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    sqlite3_str **s = sqlite3_aggregate_context(ctx, sizeof *s);
    Row r = {sqlite3_value_int64(argv[0]), 0, {0}};
    int aa = s ? q8(argv[1], r.v) : 0;
    if (aa) {
        *s = *s ? *s : sqlite3_str_new(0);
        r.inv = 1 / sqrtf((float)aa);
        sqlite3_str_append(*s, (const char *)&r, sizeof r);
    }
}

static void vspace_final(sqlite3_context *ctx) {
    sqlite3_str **s = sqlite3_aggregate_context(ctx, 0);
    if (s && *s) {
        int n = sqlite3_str_length(*s);
        sqlite3_result_blob(ctx, sqlite3_str_finish(*s), n, sqlite3_free);
    }
}

static int need(int kind) {
    static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
    static int st[3];
    if (__atomic_load_n(&st[kind], __ATOMIC_ACQUIRE)) {
        return st[kind] > 0;
    }
    if (kind && !need(0)) {
        return 0;
    }
    pthread_mutex_lock(&mu);
    if (!st[kind]) {
        int ok = kind == 0 ? open_model(&m.t, "", HF "embeddinggemma-2-Q8_0.gguf")
               : kind == 1 ? open_model(&m.v, ".vision", HF "mmproj-embeddinggemma-2-Q8_0.gguf")
               : open_model(&m.lm, ".lm", LM "model.safetensors");
        __atomic_store_n(&st[kind], ok ? 1 : -1, __ATOMIC_RELEASE);
    }
    pthread_mutex_unlock(&mu);
    return st[kind] > 0;
}

static void embed_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    const char *s = (const char *)sqlite3_value_text(argv[0]);
    if (!need(0)) {
        sqlite3_result_error(ctx, "gemma: cannot load model", -1);
    } else if (s) {
        int ids[T], n = framed(s, ids), tok = sqlite3_user_data(ctx) != 0;
        uint8_t *mem = arena(ARENA), *a = mem;
        float *x = push(&a, sizeof(float) * ((n + 3) & ~3) * D), o[OUT];
        for (int t = 0; t < n; t++) {
            lookup(m.t.w[0], ids[t], x + t * D);
        }
        int nb = tok ? (int)sizeof(float) * n * OUT : OUT;
        void *res = sqlite3_malloc(nb);
        embed(x, n, tok, tok ? res : o, a);
        if (!tok) {
            quant(o, OUT, 127, res);
        }
        munmap(mem, ARENA);
        sqlite3_result_blob(ctx, res, nb, sqlite3_free);
    }
}

typedef struct {
    float *kv[ES], *rlg, rlz, *x, *logits;
    uint8_t *xq, *a;
    int *ids, n, kv_off[ES];
} Lm;

static struct {
    pthread_mutex_t mu;
    Lm *lm;
} cache = {PTHREAD_MUTEX_INITIALIZER};

static float logz(const float *logits) {
    float max = softcap(vmax(logits, LV)), z = 0;
    for (int j = 0; j < LV; j++) {
        z += fexp(softcap(logits[j]) - max);
    }
    return max + logf(z);
}

static void forward(Lm *lm, const int *ids, int n, int p0, const int *pos, const uint64_t *anc, float *tail, int len,
                    int seqs, int layers, uint8_t *a) {
    int n4 = n == 1 ? n : (n + 3) & ~3, pbuf[BATCH], *sx = push(&a, sizeof(int) * n4);
    if (!pos) {
        for (int t = 0; t < n; t++) {
            pbuf[t] = seqs ? p0 : p0 + t;
        }
        pos = pbuf;
    }
    float *sc = push(&a, sizeof(float) * n4), *pl = push(&a, sizeof(float) * n4 * EP);
    int8_t *x0q = push(&a, (size_t)n4 * ED);
    for (int t = 0; t < n4; t++) {
        int8_t *qt = x0q + (size_t)t * ED;
        if (t >= n) {
            sc[t] = 1, sx[t] = 0, memset(qt, 0, ED);
            continue;
        }
        int sm = 0;
        sc[t] = m.lm.w[0].s[ids[t]];
        for (int j = 0; j < ED; j++) {
            sm += qt[j] = (int8_t)wq(m.lm.w[0], ids[t], j);
        }
        sx[t] = sm;
        float s = sc[t] * sqrtf(ED);
        for (int j = 0; j < ED; j++) {
            lm->x[t * ED + j] = qt[j] * s;
        }
    }
    W w1 = m.lm.w[1];
    for (int l = 0; l < layers; l++) {
        const W *b = m.lm.w + 5 + 17 * l;
        int hd = b[4].k, src = l < ES ? l : ES - 3 + hd / 256;
        Kv kv = {lm->kv[src], tail ? tail + (size_t)lm->kv_off[src] * len : 0, lm->n, seqs ? KVW * len : 0, hd,
                 l >= ES, pos, anc};
        mq((W){w1.p + (size_t)l * EP * ED, w1.s + l * EP, ED, EP, 8}, x0q, sx, sc, n, pl);
        rms(pl, pl, n, m.lm.w[2]);
        for (int t = 0; t < n; t++) {
            const uint8_t *e = m.lm.w[4].p + ((size_t)ids[t] * EL + l) * EP / 2;
            float ps = m.lm.w[4].s[ids[t] * EL + l] * 16;
            for (int j = 0; j < EP; j++) {
                float tok = ((e[j / 2] >> 4 * (j % 2) & 15) - 8) * ps;
                pl[t * EP + j] = (pl[t * EP + j] + tok) * M_SQRT1_2;
            }
        }
        layer(b, lm->x, n, hd == 512 ? LT : 512, 0, a, &kv, pl);
    }
}

static float *head(Lm *lm, int n, uint8_t *a) {
    rms((float *)a, lm->x, n, m.lm.w[3]);
    lin(m.lm.w[0], (float *)a, n, lm->logits, lm->xq);
    return lm->logits;
}

static Lm *lm_new(void) {
    uint8_t *a = arena(LMARENA);
    if (a == MAP_FAILED) {
        return 0;
    }
    Lm *lm = push(&a, sizeof(Lm));
    lm->ids = push(&a, LT * sizeof(int));
    lm->rlg = push(&a, LV * sizeof(float));
    for (int l = 0, off = 0; l < ES; l++) {
        int width = 2 * m.lm.w[9 + 17 * l].k;
        lm->kv_off[l] = off, off += width;
        lm->kv[l] = push(&a, (size_t)LT * width * sizeof(float));
    }
    lm->x = push(&a, BATCH * ED * sizeof(float));
    lm->logits = push(&a, BATCH * LV * sizeof(float)), lm->xq = push(&a, BATCH * (ED + 8));
    lm->a = a;
    return lm;
}

static void drop(void *lo, void *hi) {
    uintptr_t p = ((uintptr_t)lo + 4095) & ~(uintptr_t)4095;
    if ((uintptr_t)hi > p) {
        madvise((void *)p, (uintptr_t)hi - p, MADV_DONTNEED);
    }
}

static void release(Lm *lm) {
    drop(lm->x, (uint8_t *)lm + LMARENA);
    pthread_mutex_unlock(&cache.mu);
}

static Lm *acquire(sqlite3_context *ctx, sqlite3_value *arg) {
    const char *s = (const char *)sqlite3_value_text(arg);
    int len = sqlite3_value_bytes(arg), lcp = 0;
    int suffix[] = {END, 107, 105, 4368, 107};
    if (!s) {
        return 0;
    } else if (len > LT - 16 - BATCH) {
        sqlite3_result_error_toobig(ctx);
        return 0;
    } else if (!need(2)) {
        sqlite3_result_error(ctx, "gemma: cannot load model", -1);
        return 0;
    }
    pthread_mutex_lock(&cache.mu);
    Lm *lm = cache.lm ? cache.lm : (cache.lm = lm_new());
    if (!lm) {
        pthread_mutex_unlock(&cache.mu);
        sqlite3_result_error_nomem(ctx);
        return 0;
    }
    uint8_t *a = lm->a;
    char *user = push(&a, len + 6);
    int *ids = push(&a, LT * sizeof(int));
    memcpy(user, "user\n", 5), memcpy(user + 5, s, len);
    int n = 2 + tokenize(user, len + 5, ids + 2, LT - 7);
    ids[0] = 2, ids[1] = 105;
    memcpy(ids + n, suffix, sizeof suffix), n += 5;
    while (lcp < n && lcp < lm->n && ids[lcp] == lm->ids[lcp]) {
        lcp++;
    }
    for (int l = 0, hd; l < ES; l++) {
        hd = m.lm.w[9 + 17 * l].k, drop(lm->kv[l] + (size_t)lcp * 2 * hd, lm->kv[l] + (size_t)lm->n * 2 * hd);
    }
    memcpy(lm->ids + lcp, ids + lcp, (n - lcp) * sizeof(int)), lm->n = n;
    if (lcp < n) {
        for (int pos = lcp; pos < n - 1; pos += BATCH) {
            int cnt = n - 1 - pos < BATCH ? n - 1 - pos : BATCH;
            forward(lm, lm->ids + pos, cnt, pos, 0, 0, 0, 0, 0, ES, lm->a);
        }
        forward(lm, lm->ids + n - 1, 1, n - 1, 0, 0, 0, 0, 0, EL, lm->a);
        memcpy(lm->rlg, head(lm, 1, lm->a), sizeof(float) * LV);
        lm->rlz = logz(lm->rlg);
    }
    return lm;
}

typedef struct {
    uint64_t byt[256], next[64], start;
    int n, err;
    const char *p;
} Re;
typedef struct {
    uint64_t first, last;
    int nul;
} Frag;

static void tokens_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    const char *s = (const char *)sqlite3_value_text(argv[0]);
    if (!need(0)) {
        sqlite3_result_error(ctx, "gemma: cannot load model", -1);
    } else if (s) {
        int ids[T], n = framed(s, ids), at = 0;
        sqlite3_str *r = sqlite3_str_new(0);
        for (int t = 0; t < n; t++) {
            int len = tok_span(ids[t]).n;
            sqlite3_str_appendf(r, "%c[%d,%d]", t ? ',' : '[', at, at + len);
            at += len;
        }
        sqlite3_str_appendchar(r, 1, ']');
        sqlite3_result_text(ctx, sqlite3_str_finish(r), -1, sqlite3_free);
    }
}

static void re_link(Re *r, uint64_t from, uint64_t to) {
    for (; from; from &= from - 1) {
        r->next[__builtin_ctzll(from)] |= to;
    }
}

static int re_ch(Re *r, uint64_t bit) {
    int c = (uint8_t)*r->p++;
    if (c != '\\' || !*r->p) {
        return c;
    } else if ((c = (uint8_t)*r->p++) == 'L') {
        for (int i = 0; i < 256; i++) {
            if ((i >= 'A' && i <= 'Z') || (i >= 'a' && i <= 'z') || i >= 0x80) {
                r->byt[i] |= bit;
            }
        }
        return -1;
    }
    return c == 'n' ? '\n' : c;
}

static Frag re_alt(Re *r);

static Frag re_atom(Re *r) {
    if (*r->p == '(') {
        r->p++;
        Frag f = re_alt(r);
        return r->err |= *r->p != ')', r->p += *r->p == ')', f;
    }
    if (r->n >= 63 || !*r->p || strchr(")|*+?", *r->p)) {
        return r->err = 1, (Frag){0};
    }
    uint64_t bit = 1ull << r->n++;
    if (*r->p == '[') {
        int neg = *++r->p == '^' ? (r->p++, 1) : 0;
        for (int first = 1; *r->p && (*r->p != ']' || first); first = 0) {
            int c = re_ch(r, bit), e = c >= 0 && *r->p == '-' && r->p[1] && r->p[1] != ']' ? (r->p++, re_ch(r, bit)) : c;
            for (int i = c; c >= 0 && i <= e; i++) {
                r->byt[i] |= bit;
            }
        }
        r->err |= *r->p != ']', r->p += *r->p == ']';
        for (int i = 0; neg && i < 256; i++) {
            r->byt[i] ^= bit;
        }
    } else if (*r->p == '.') {
        r->p++;
        for (int i = 1; i < 256; i++) {
            r->byt[i] |= i != '\n' ? bit : 0;
        }
    } else {
        int c = re_ch(r, bit);
        if (c >= 0) {
            r->byt[c] |= bit;
        }
    }
    return (Frag){bit, bit, 0};
}

static Frag re_alt(Re *r) {
    Frag a = {0};
    for (;;) {
        Frag f = {0, 0, 1};
        while (*r->p && *r->p != '|' && *r->p != ')' && !r->err) {
            Frag g = re_atom(r);
            for (; *r->p && strchr("?*+", *r->p); r->p++) {
                if (*r->p != '?') {
                    re_link(r, g.last, g.first);
                }
                g.nul |= *r->p != '+';
            }
            re_link(r, f.last, g.first);
            f.first = f.nul ? f.first | g.first : f.first;
            f.last = g.nul ? f.last | g.last : g.last, f.nul &= g.nul;
        }
        a.first |= f.first, a.last |= f.last, a.nul |= f.nul;
        if (*r->p != '|' || r->err) {
            return a;
        }
        r->p++;
    }
}

static int re_compile(Re *r, const char *pat) {
    r->p = pat;
    Frag f = re_alt(r);
    re_link(r, f.last, 1ull << r->n);
    r->start = f.first | (uint64_t)f.nul << r->n;
    return !r->err && !*r->p;
}

static uint64_t re_step(const Re *r, uint64_t s, int id) {
    if (id <= END) {
        return id == END || id == 1 ? s & 1ull << r->n : 0;
    }
    Str t = tok_span(id);
    for (uint64_t i = 0; i < t.n && s; i++) {
        uint64_t out = 0;
        for (uint64_t bm = s & r->byt[(uint8_t)t.s[i]]; bm; bm &= bm - 1) {
            out |= r->next[__builtin_ctzll(bm)];
        }
        s = out;
    }
    return s;
}

static void generate_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    if (argc < 2 || argc > 5) {
        sqlite3_result_error(ctx, "gemma: generate expects 2-5 args", -1);
        return;
    }
    sqlite3_int64 requested = sqlite3_value_int64(argv[1]);
    int nb = argc > 3 ? sqlite3_value_int(argv[3]) : 1, ids[BATCH] = {0};
    float temp = argc > 2 ? sqlite3_value_double(argv[2]) : 0;
    const char *pat = argc > 4 ? (const char *)sqlite3_value_text(argv[4]) : 0;
    Re re = {0};
    uint64_t rng[BATCH], st[BATCH];
    if (nb < 1 || nb > BATCH) {
        sqlite3_result_error(ctx, "gemma: n must be 1-64", -1);
        return;
    } else if (pat && !re_compile(&re, pat)) {
        sqlite3_result_error(ctx, "gemma: bad regex", -1);
        return;
    }
    Lm *lm = acquire(ctx, argv[0]);
    if (!lm) {
        return;
    }
    int limit = LT - lm->n + 1, count = requested <= 0 ? 0 : requested < limit ? (int)requested : limit;
    int len = count > 1 ? count - 1 : 0;
    size_t tb = (size_t)nb * KVW * len * sizeof(float);
    if (tb > (size_t)((uint8_t *)lm + LMARENA - lm->a) - (64 << 20)) {
        release(lm);
        sqlite3_result_error_nomem(ctx);
        return;
    }
    uint8_t *a = lm->a;
    float *tail = len ? push(&a, tb) : 0;
    sqlite3_str *out[BATCH];
    for (int b = 0; b < nb; b++) {
        out[b] = sqlite3_str_new(0), rng[b] = b + 1, st[b] = re.start;
    }
    for (int step = 0, live = nb; step < count && live; step++) {
        if (step) {
            forward(lm, ids, nb, lm->n + step - 1, 0, 0, tail, len, 1, EL, a);
        }
        float *logits = step ? head(lm, nb, a) : lm->rlg;
        for (int b = 0; b < nb; b++) {
            if (ids[b] == END || ids[b] == 1) {
                continue;
            }
            float *row = logits + (step ? (size_t)b * LV : 0), best = -INFINITY, zcut = -INFINITY, rmin = -INFINITY;
            if (temp > 0 && !pat) {
                float zm = 30 * tanhf(vmax(row, LV) / 30) - 3;
                rmin = zm <= -30 ? -INFINITY : 15 * logf((30 + zm) / (30 - zm));
            }
            uint64_t next = 0, s;
            int id = END;
            for (int j = 0; j < LV; j++) {
                rng[b] = rng[b] * 6364136223846793005ull + 1442695040888963407ull;
                if (row[j] < rmin || ((rng[b] >> 56) < 255 && row[j] <= zcut)) {
                    continue;
                }
                float z = 30 * tanhf(row[j] / 30);
                float g = temp > 0 ? z - temp * logf(-logf(((rng[b] >> 41) + .5f) * 0x1p-23f)) : z;
                if (g > best && (s = pat ? re_step(&re, st[b], j) : 1)) {
                    id = j, best = g, next = s;
                    float lo = best - 5.546f * temp;
                    zcut = lo <= -30 ? -INFINITY : lo >= 30 ? INFINITY : 15 * logf((30 + lo) / (30 - lo));
                }
            }
            st[b] = next;
            if ((ids[b] = id) == END || id == 1) {
                live--;
            } else {
                Str t = tok_span(id);
                for (uint64_t i = 0; i < t.n; i++) {
                    uint8_t ch = t.s[i];
                    if (ch == '"' || ch == '\\' || ch == '\n' || ch == '\r' || ch == '\t') {
                        sqlite3_str_appendf(out[b], "\\%c", ch == '\n' ? 'n' : ch == '\r' ? 'r' : ch == '\t' ? 't' : ch);
                    } else if (ch < 0x20) {
                        sqlite3_str_appendf(out[b], "\\u%04x", ch);
                    } else {
                        sqlite3_str_appendchar(out[b], 1, ch);
                    }
                }
            }
        }
    }
    release(lm);
    sqlite3_str *res = sqlite3_str_new(0);
    int ok = 1;
    for (int b = 0; b < nb; b++) {
        ok &= !pat || (st[b] & 1ull << re.n);
        sqlite3_str_appendf(res, "%c\"%z\"", b ? ',' : '[', sqlite3_str_finish(out[b]));
    }
    sqlite3_str_appendchar(res, 1, ']');
    if (ok) {
        int rlen = sqlite3_str_length(res);
        sqlite3_result_text(ctx, sqlite3_str_finish(res), rlen, sqlite3_free);
    } else {
        sqlite3_free(sqlite3_str_finish(res));
        sqlite3_result_error(ctx, "gemma: generation did not match regex", -1);
    }
}

static void logprob_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    if (sqlite3_value_type(argv[1]) == SQLITE_NULL) {
        return;
    }
    const char *s = (const char *)sqlite3_value_text(argv[1]), *end = s + sqlite3_value_bytes(argv[1]), *p = s;
    Lm *lm = acquire(ctx, argv[0]);
    if (!lm) {
        return;
    }
    uint8_t *a = lm->a;
    float *tail = push(&a, sizeof(float) * KVW * BATCH);
    sqlite3_str *res = sqlite3_str_new(0);
    int tid[BATCH], tpos[BATCH], tpar[BATCH], leaf[BATCH], nt = 0, nc = 0, out_n = 0;
    uint64_t tanc[BATCH];
    for (int done = 0; !done;) {
        const char *q = p ? memchr(p, 0, end - p) : 0;
        int ids[BATCH], k = p ? tokenize(p, (q ? q : end) - p, ids, BATCH - 2) : 0;
        if (nc && (!p || nt + k > BATCH || nc == BATCH)) {
            float *lg = 0, lz[BATCH], cum[BATCH];
            if (nt) {
                forward(lm, tid, nt, 0, tpos, tanc, tail, nt, 0, EL, a);
                lg = head(lm, nt, a);
                for (int u = 0; u < nt; u++) {
                    lz[u] = logz(lg + (size_t)u * LV);
                    int par = tpar[u];
                    cum[u] = par < 0 ? softcap(lm->rlg[tid[u]]) - lm->rlz
                                     : cum[par] + softcap(lg[(size_t)par * LV + tid[u]]) - lz[par];
                }
            }
            for (int i = 0; i < nc; i++) {
                int u = leaf[i];
                double lp = u < 0 ? softcap(lm->rlg[END]) - lm->rlz
                                  : cum[u] + softcap(lg[(size_t)u * LV + END]) - lz[u];
                sqlite3_str_appendf(res, "%c%.9g", out_n++ ? ',' : '[', lp);
            }
            nt = nc = 0;
        }
        if (!p) {
            done = 1;
        } else {
            int par = -1;
            for (int j = 0; j < k; j++) {
                int u = -1;
                for (int i = 0; i < nt; i++) {
                    if (tpar[i] == par && tid[i] == ids[j]) {
                        u = i;
                        break;
                    }
                }
                if (u < 0) {
                    u = nt++, tid[u] = ids[j], tpar[u] = par, tpos[u] = lm->n + j;
                    tanc[u] = (par < 0 ? 0 : tanc[par]) | (1ull << u);
                }
                par = u;
            }
            leaf[nc++] = par, p = q ? q + 1 : 0;
        }
    }
    sqlite3_str_appendchar(res, 1, ']');
    release(lm);
    sqlite3_result_text(ctx, sqlite3_str_finish(res), -1, sqlite3_free);
}

static void embed_image_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    const uint8_t *rgb = sqlite3_value_blob(argv[0]);
    int nb = sqlite3_value_bytes(argv[0]), s = sqrt(nb / 3), no = s / 48, ni = no * no;
    if (!rgb || s % 48 || 3 * s * s != nb || !no || ni + 4 > 512) {
        return;
    }
    if (!need(1)) {
        sqlite3_result_error(ctx, "gemma: cannot load vision model", -1);
    } else {
        uint8_t *mem = arena(ARENA), *a = mem;
        float *x = push(&a, sizeof(float) * ((ni + 7) & ~3) * D), o[OUT];
        lookup(m.t.w[0], 2, x), lookup(m.t.w[0], 255999, x + D);
        vit(rgb, s, x + 2 * D, a);
        lookup(m.t.w[0], 258882, x + (ni + 2) * D), lookup(m.t.w[0], 1, x + (ni + 3) * D);
        embed(x, ni + 4, 0, o, a);
        munmap(mem, ARENA);
        int8_t *res = sqlite3_malloc(OUT);
        quant(o, OUT, 127, res);
        sqlite3_result_blob(ctx, res, OUT, sqlite3_free);
    }
}

static void vnear_sql(sqlite3_context *ctx, int argc, sqlite3_value **argv) {
    int8_t q[OUT];
    const Row *r = argc >= 3 && argc <= 4 ? sqlite3_value_blob(argv[0]) : 0;
    if (!r || !q8(argv[1], q)) {
        return;
    }
    int n = sqlite3_value_bytes(argv[0]) / (int)sizeof(Row), k = sqlite3_value_int(argv[2]), kn = 0, skip = argc > 3;
    sqlite3_int64 sk = skip ? sqlite3_value_int64(argv[3]) : 0;
    k = k < 0 ? 0 : k > n ? n : k;
    struct {
        float s;
        sqlite3_int64 key;
    } *top = malloc(sizeof *top * (k + 1));
    for (int i = 0; k && i < n; i++) {
        float sc = dot8(q, r[i].v) * r[i].inv;
        if ((skip && r[i].key == sk) || (kn == k && sc <= top[k - 1].s)) {
            continue;
        }
        int p = kn < k ? kn++ : k;
        for (; p > 0 && sc > top[p - 1].s; p--) {
            top[p] = top[p - 1];
        }
        top[p].s = sc, top[p].key = r[i].key;
    }
    sqlite3_str *out = sqlite3_str_new(0);
    sqlite3_str_appendchar(out, 1, '[');
    for (int i = 0; i < kn; i++) {
        sqlite3_str_appendf(out, i ? ",%lld" : "%lld", top[i].key);
    }
    sqlite3_str_appendchar(out, 1, ']');
    free(top);
    sqlite3_result_text(ctx, sqlite3_str_finish(out), -1, sqlite3_free);
}

int sqlite3_gemma_init(sqlite3 *db, char **err, const sqlite3_api_routines *api) {
    SQLITE_EXTENSION_INIT2(api);
    int f = SQLITE_UTF8 | SQLITE_DETERMINISTIC;
    return sqlite3_create_function(db, "embed", 1, f, 0, embed_sql, 0, 0) ||
           sqlite3_create_function(db, "embed_tokens", 1, f, (void *)1, embed_sql, 0, 0) ||
           sqlite3_create_function(db, "tokens", 1, f, 0, tokens_sql, 0, 0) ||
           sqlite3_create_function(db, "generate", -1, f, 0, generate_sql, 0, 0) ||
           sqlite3_create_function(db, "logprob", 2, f, 0, logprob_sql, 0, 0) ||
           sqlite3_create_function(db, "embed_image", 1, f, 0, embed_image_sql, 0, 0) ||
           sqlite3_create_function(db, "dot", 2, f, 0, dot_sql, 0, 0) ||
           sqlite3_create_function(db, "vmean", 1, f, 0, 0, vmean_step, vmean_final) ||
           sqlite3_create_function(db, "vsub", 2, f, 0, vbin_sql, 0, 0) ||
           sqlite3_create_function(db, "vorth", 2, f, (void *)1, vbin_sql, 0, 0) ||
           sqlite3_create_function(db, "vpack", 1, f, 0, vpack_sql, 0, 0) ||
           sqlite3_create_function(db, "vspace", 2, f, 0, 0, vspace_step, vspace_final) ||
           sqlite3_create_function(db, "vnear", -1, f, 0, vnear_sql, 0, 0);
}
