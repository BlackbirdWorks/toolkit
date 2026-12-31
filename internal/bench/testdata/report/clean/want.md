# semaffore (Rust) vs semaphore (Go), HTTP-only OFREP, pod limits 0.5 CPU / 250m

Equality: 2 requests; status equal 2; status and JSON body equal 2; byte-identical bodies 1; ETag, Cache-Control and Vary equal 2.


| case | Go rps | Go p50 ms | Go p99 ms | Rust rps | Rust p50 ms | Rust p99 ms | rps ratio (R/G) | p99 ratio (R/G) | Go codes/errors | Rust codes/errors |
|---|---|---|---|---|---|---|---|---|---|---|
| a_single_plain | 1000 | 1.23 | 5.68 | 2001 | 0.51 | 2.35 | 2.00 | 0.41 | {'200': 20000} {} | {'200': 40000} {} |
| b_single_segment | 500 | 2.00 | 8.50 | 1000 | 1.00 | 4.25 | 2.00 | 0.50 | {'200': 10000} {} | {'200': 20000} {} |

| metric | Go | Rust | ratio (R/G) |
|---|---|---|---|
| start to /readyz (s) | 0.43 | 0.12 | 0.29 |
| idle after load RSS (MiB, docker stats) | 32.5 | 16.25 | 0.50 |
| peak RSS during load (MiB) | 64.0 | 32.0 | 0.50 |
| idle after load CPU (%) | 0.12 | 0.05 | 0.41 |
| binary size (bytes) | 24000000 | 12000000 | 0.50 |
| S3 change to new answer (s, poll 30 s) | 12.1 | 10.5 | 0.87 |

OOMKilled: Go false, Rust false. Load average (1 min) at start/end: Go 1.20/1.50, Rust 1.25/1.40.

Valkey commands during each measured window (INFO commandstats delta):
- a_single_plain: Go {}, Rust {}
- b_single_segment: Go {'smismember': 500}, Rust {'smismember': 500}

Load average (1 min) before each case: a_single_plain: Go 1.21 Rust 1.26; b_single_segment: Go 1.30 Rust 1.32
Usage export, tracing and metrics are off on Go and absent in semaffore. One run, no tuning.
