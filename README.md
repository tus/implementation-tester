# Implementation Tester

Shows which parts of the [tus 1.0 protocol](https://tus.io/protocols/resumable-upload) servers really support. It starts
them, sends requests, and compares the answers and the stored files with the protocol. What a server advertises or
documents does not count.

## Run

```sh
./compat          # build and check all servers, write results/
go test ./...     # test the tester itself
```

This needs Go, Node.js, npm, git and tar, on Linux or macOS. It takes less than a minute. The servers are built from
checkouts in `~/code` (or `-repos DIR`). These are only read: the commit of `origin/HEAD` is exported to a temporary
directory. Run `git fetch` in a checkout to test something newer. The network is only needed for build dependencies.

`results/tus-1.0.md` has a table with a reason for everything that is not simply supported. `results/requests.txt` has all
requests and answers. Git ignores both. `results` must be a directory and no link.

If a server cannot be built or started, or gives no complete answer to a request, there is no table, only an error with
the last output of the server, and `requests.txt` ends there. That a server fails a check is no error. An interruption
stops everything that was started.

## Labels

The first one that is true counts:

- **fails**: a MUST is broken, stored bytes are wrong, acknowledged bytes are lost, or an advertised extension does not
  work. This is an accusation, so the report quotes the sentence of the protocol. A rare case has a row of its own, so
  that it does not mark the ordinary use. A header with a value that no answer may have always counts in "core: headers of
  every answer", and also in a row that needs the value.
- **not supported**: the server refuses or ignores something that it need not have.
- **not tested**: what the row is about did not happen, or the server was too slow or kept the upload locked (423). If not
  even a simple upload works, "core: HEAD" and "core: PATCH" say so, and no other row fails because of that.
- **misses a SHOULD**: it works, but a recommendation is not followed.
- **supported**: everything else. What the protocol allows (MAY) is never held against a server.

A server on the same machine has 25 seconds for every answer, and for whatever it may do later, such as joining partial
uploads. It may accept data in parts, however small. After a minute, a check that still makes progress is "not tested".

## What is not covered

- Only one request is sent at a time, over HTTP/1.1.
- Servers are not restarted, and only store files on the local disk.
- Whether an expired upload is really removed, because that is a MAY.
- Whether the answer to a refused `PATCH` also has `Upload-Expires`.
- Checksums in trailers, `X-HTTP-Method-Override` with other methods than PATCH, `DELETE` with another version, and
  whether `Tus-Version` is sorted.
- Whether `OPTIONS` names the same extensions and limits when a request has a `Tus-Resumable` header.
- Exact size limits above 10 MB, and problems that need more than 50 kB of data. If the limit of a server is below what a
  row sends (5 bytes to 50 kB), that row is "not tested".
- Without a working creation of uploads, nearly everything is "not tested".

A `HEAD` that is refused because of its version need not have `Cache-Control: no-store`: the server MUST NOT process such a
request, so the rules for `HEAD` do not apply. All other answers to `HEAD` need it, also 404 and 410.

## Add a server

Create `implementations/<name>/`, where `<name>` is also the name of the checkout, with two executable scripts:

- `build.sh SOURCE` builds the exported sources in the directory `SOURCE`, and leaves the result there.
- `run.sh SOURCE DIR` runs the server, and must not end before it. The tester stops it.

When a script ends or is stopped, all its children are killed.

The server must listen on a free port of `127.0.0.1`, and then print the URL to create uploads, which must be
`http://127.0.0.1:PORT/files`. The `Location` of an upload must be `/files/ID`, or the same with `http://127.0.0.1:PORT`
before it. The ID can have letters, digits, `%XX` and `_.~+=,@:-`, but does not begin with a period. A query may follow.
The tester uses no other URLs. The bytes of a finished upload must be in the ordinary file `DIR/ID`, with the ID as it is
in the URL. An empty upload needs a file, too.

These variables are set. If the server has no such option, ignore them:

| Variable | Meaning |
| --- | --- |
| `MAX_SIZE` | largest upload in bytes. Another limit is fine if `Tus-Max-Size` names it |
| `EXPIRE_MS` | lifetime of unfinished uploads in milliseconds, 0 for no limit |

## Add a check

Add an entry to `rows` in `internal/compat/rows.go`, with the sentences of the protocol that it is about. Then add a
broken server to `defects` in `internal/compat/compat_test.go`, with all rows that must say so.

## IETF draft

`internal/protocols` and `internal/network` have the start of a client for Resumable Uploads for HTTP, the IETF draft.
Nothing uses it.
