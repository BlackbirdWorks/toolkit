# semaffore (Rust) vs semaphore (Go), HTTP-only OFREP, pod limits 0.5 CPU / 250m

Equality: 2 requests; status equal 2; status and JSON body equal 0; byte-identical bodies 0; ETag, Cache-Control and Vary equal 2.

- DIFF /nonjson {'context': {'flag': True, 'off': False, 'empty': None, 'list': [1, "a'b", 'c\nd\te\\f'], 'quote': 'both \'" here'}}: go 200 `plain text` / rust 200 `other text`
- DIFF /arr {'context': {'arr': [1, 2]}}: go 200 `[1, 2, true, null, {"a": 1}]` / rust 200 `[1, 2, true, null, {"a": 2}]`

| case | Go rps | Go p50 ms | Go p99 ms | Rust rps | Rust p50 ms | Rust p99 ms | rps ratio (R/G) | p99 ratio (R/G) | Go codes/errors | Rust codes/errors |
|---|---|---|---|---|---|---|---|---|---|---|
| c1 | 50 | 1.50 | 2.50 | 100 | 0.75 | 1.25 | 2.00 | 0.50 | {'200': 50} {"e'q": 1} | {'200': 100} {} |

| metric | Go | Rust | ratio (R/G) |
|---|---|---|---|
| start to /readyz (s) | 0 | 0.5 | - |
| idle after load RSS (MiB, docker stats) | 1.23 | 0.61 | 0.50 |
| peak RSS during load (MiB) | 2.0 | 1.0 | 0.50 |
| idle after load CPU (%) | 0.0 | 0.0 | - |
| binary size (bytes) | 1000 | 500 | 0.50 |
| S3 change to new answer (s, poll 30 s) | 3.46 | None | - |

OOMKilled: Go false, Rust false. Load average (1 min) at start/end: Go 0.10/0.20, Rust 0.12/0.22.

Valkey commands during each measured window (INFO commandstats delta):
- c1: Go {'get': 3}, Rust {'get': 3}

Load average (1 min) before each case: c1: Go 0.11 Rust 0.13
Usage export, tracing and metrics are off on Go and absent in semaffore. One run, no tuning.
