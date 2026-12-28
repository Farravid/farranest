# Measuring what Farranest spends

`measure.mjs` builds the images, starts Farranest with a large invented house and prints a Markdown table: CPU and memory at rest, start-up time, sizes, API latency, time to the first screen and the memory of `farranest-archify`. It changes nothing in the product.

It needs Linux with cgroup v2, podman, Go and Node 24, the ports 18080, 18081 and 18222 free, and a machine with nothing else running: it waits while others use more than two cores, and repeats a measure they disturbed. It takes about twenty minutes, plus the build, and removes its containers and volumes when it ends. The images `localhost/farranest-perf-*` stay, for `--no-build`.

```sh
node scripts/perf/measure.mjs --out first.md               # also writes first.json
node scripts/perf/measure.mjs --no-build --out second.md
node scripts/perf/measure.mjs --compare first.json second.json
node scripts/perf/measure.mjs --quick --no-build           # five minutes: does the script work? not a measurement
```

Two runs in a row differ by less than 10 % in CPU, memory of the hub, start-up, sizes, first screen and the slow routes. The exceptions are the routes that answer in under 5 ms, where the difference is a fraction of a millisecond, and the memory of archify after drawing, which is nearly all page cache that the kernel frees when it likes.

The house is the demo plus what `house/` adds: five simulated machines with 18 containers each, connected over the real agent channel and reporting every 30 seconds, copies of the demo's monitors with their history, and a month of metrics for every machine. `GET /monitors` lists 144, because the containers and thresholds of the new machines bring monitors of their own.

## Finding what spends it

```sh
node scripts/perf/measure.mjs --no-build --profile out/
go tool pprof -top out/cpu-closed.pprof
npm ci && node scripts/perf/bundle.mjs
```

`--profile` builds another binary with `trace.go.txt` laid over `internal/store` (`go build -overlay`), which serves pprof and the cost of each SQL statement on `127.0.0.1:6060`. Neither the repository's own build nor the published image contains it. It writes the CPU and memory profiles, the statements (`queries-*.json`), the calls the web makes (`calls.json`) and the database, for `EXPLAIN QUERY PLAN`.

## What it leaves out

The demo simulates Docker, the monitors' checks and the network scan, so their cost does not show here: reading the Docker socket, HTTP and TLS connections of the checks, DNS. Measure those on a real installation.
