# slgo

SeedLink protocol basic implementation in pure Go.

slgo implements a lightweight SeedLink server/provider/consumer stack suitable for testing and simple deployments. It includes example provider and consumer implementations that demonstrate how to publish seismic-like sample data into the SeedLink pipeline and serve it to SeedLink clients (for example the Swarm client).

## Preview

![Swarm Screenshot](https://raw.githubusercontent.com/bclswl0827/slgo/master/preview/swarm.png)

## Features

- **SeedLink server**: minimal SeedLink server implementation.
- **Provider interface**: implement `GetStations()`, `GetStreams()`, `QueryHistory()` to supply station/stream metadata and historical data.
- **Consumer interface**: subscribe/unsubscribe to live data published by your data source.
- **Example**: runnable example in the `example/` directory showing a simple provider, consumer and a message bus generating sample waveforms.

## Installation

Requires Go 1.20 or later.

To fetch the module for use in other projects:

```shell
$ go get github.com/bclswl0827/slgo
```

To run the included example server locally:

```shell
$ go run ./example
```

The example launches a SeedLink server on `0.0.0.0:18000` by default and publishes synthetic data into the message bus. Test it with a SeedLink client such as Swarm (https://volcanoes.usgs.gov/software/swarm/download.shtml).

## Quick Usage

Create a server by providing implementations of the provider, consumer and hooks interfaces and call `Start`:

```go
server := slgo.New(myProvider, myConsumer, myHooks)
err := server.Start(ctx, "0.0.0.0", 18000, slgo.CompressionSteim2)
```

The compression argument accepts `slgo.CompressionNone`, `slgo.CompressionSteim1`, or `slgo.CompressionSteim2`.

- `myProvider` should implement methods like `GetStations()`, `GetStreams()`, `QueryHistory(start,end,channels)`.
- `myConsumer` should implement `Subscribe(clientId, channels, handler)` and `Unsubscribe(clientId)`.

See the reference implementations in the `example` directory: [example/provider.go](example/provider.go#L1-L200) and [example/consumer.go](example/consumer.go#L1-L200).

## History and connection limits

Existing `handlers.SeedLinkProvider` implementations still work. The server selects the first supported path below, without retrying another path after a partial response:

1. `handlers.SeedLinkRecordProvider.StreamRecords` yields one `handlers.SeedLinkRecord` at a time. Use this for already encoded MiniSEED archives.
2. `handlers.SeedLinkHistoryStreamer.StreamHistory` yields batches of raw `[]handlers.SeedLinkDataPacket`. See [example/provider.go](example/provider.go). Use a database cursor or file iterator rather than collecting the entire window. Each batch is flushed before `yield` returns; around 126 records per batch is a good starting point.
3. `QueryHistory` returns the full slice. Sorted results are read directly; unsorted results are copied and stably sorted. Keep the returned data immutable. This legacy call cannot be interrupted by context cancellation.

For both optional interfaces, return all matching records overlapping `[start, end)` in nondecreasing start-time order **across channels and batches**. Call `yield` synchronously, propagate its errors, and stop when `ctx.Done()` fires (disconnect, BYE, shutdown or queue overflow). Pass `ctx` to database calls. Raw sample storage may be reused after `yield` returns.

`SeedLinkRecord.Record` holds 512 bytes without an SL header. Supply trusted, matching `Channel`, `StartTime`, and exclusive `EndTime` metadata and the selected station/network/location. Supported MiniSEED 2 records have big-endian fixed headers, blockette 1000 (optionally after 1001), positive sample factor and multiplier with an integer product up to 32767 Hz, and INT32, STEIM1 or STEIM2 samples. Complete, non-overlapping records matching the server compression retain their original MiniSEED bytes, including the internal sequence. slgo assigns the outer SeedLink sequence. It decodes and re-encodes records only for clipping, overlap correction or encoding conversion.

Configure limits before calling `Start`:

```go
server.StreamOptions = handlers.StreamOptions{
    WriteTimeout:    30 * time.Second,
    MaxPendingBytes: 16 << 20,
}
```

Zero selects the defaults shown above; a negative value disables that limit. The pending budget counts queued live packet headers and samples while history is sent. On overflow, slgo cancels history and closes the connection instead of silently dropping data. A blocked connection write has its own timeout. `OnData` receives one callback per write, not per record: history writes can contain up to 126 complete 520-byte frames. Live data is flushed immediately.

Run `go test ./handlers -run '^$' -bench BenchmarkHistory -benchmem` to compare the three paths using preloaded data and a discard connection, excluding storage and network costs.

## Project layout

- `example/` — runnable example server, provider and consumer.
- `handlers/` — SeedLink protocol handlers and data types.
- `*.go` — core implementation and tests.

## Contributing

Contributions, issues and feature requests are welcome. Please open an issue or pull request on the upstream repository.

## License

This project is licensed under the MIT License.
