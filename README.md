# Implementation Tester

Shows which parts of the [tus 1.0 protocol](https://tus.io/protocols/resumable-upload) clients and servers really
support. What they advertise or document does not count.

- **Servers** get requests. The answers and the stored files are compared with the protocol.
- **Clients** upload files to a small server in the tester. It records every request, and can cut a connection, lose an
  answer, answer with an error, or accept only a part of the data. When the client has ended, all its requests, the
  stored bytes and what it reported are judged together.

## Run

```sh
./compat          # build and check everything, write results/
go test ./...     # test the tester itself
```

This needs Go, Node.js, npm, a JDK, curl, git and tar, on Linux or macOS. It takes about a minute. Everything is built
from checkouts in `~/code` (or `-repos DIR`). These are only read: the commit of `origin/HEAD` is exported to a
temporary directory. Run `git fetch` in a checkout to test something newer. The network is only needed for build
dependencies.

`results/tus-1.0.md` has a table for clients and one for servers, with a reason for everything that is not simply
supported. `results/requests.txt` has all requests and answers without their bodies, and the end of what each client
printed. Only `GET` requests of clients are left out, because tus has none, unless `X-HTTP-Method-Override` names
another method. Git ignores both files, and only you can read them. `results` must be a directory and no link. Run one
`./compat` at a time, because the next one replaces the results.

If something cannot be built or started, or a server gives no complete answer to a request, there is no table, only an
error with the last output, and `requests.txt` ends there. A failed check is no error. An interruption stops everything
that was started.

## Labels

The first one that is true counts:

- **fails**: a MUST is broken, stored bytes are wrong, acknowledged bytes are lost, or an advertised extension does not
  work. This is an accusation, so the report quotes the sentence of the protocol. A rare case has a row of its own, so
  that it does not mark the ordinary use. A header with a value that no answer may have always counts in "core: headers
  of every answer", and also in a row that needs the value. A client also fails if it reports a success while the server
  does not have exactly the file or before an answer confirms it, reports an error although the server had confirmed the
  finished upload, reports nothing, never ends, or uploads something when it should only remove an upload. Missing and
  wrong headers of its requests count in "core: headers of every request", and several reports in "reports exactly one
  outcome".
- **not supported**: the server refuses or ignores something that it need not have. The client cannot do it, or starts
  over instead of resuming.
- **not tested**: what the row is about did not happen, or the server was too slow or kept the upload locked (423), or
  the client program crashed, printed anything but the exact lines for its reports, sent nothing at all, or did not end
  after its report, or its last requests did not end.
  If not even a simple upload works with a server, "core: HEAD" and "core: PATCH" say so, and no other row fails because
  of that.
- **misses a SHOULD**: it works, but a recommendation is not followed.
- **stops with an error**: only for clients. It gave up and said so, although it could have finished.
- **supported**: everything else. What the protocol allows (MAY) is never held against anyone.

A server on the same machine has 25 seconds for every answer, and for whatever it may do later, such as joining partial
uploads. It may accept data in parts, however small. After a minute, a check that still makes progress is "not tested".

A client may work in small steps, too. It is stopped when it sent no request for 25 seconds, when 200 requests in a row
stored nothing, or when it has sent 50 MB, with 25 kB added for every request. After 50 MB, the check is "not tested",
because small steps can need that much. If the server refuses everything in a check, trying again without end is "not
tested".

## What is not covered

Clients:

- Pausing, starting again, and slow streams.
- Clients with real servers. The server in the tester is correct except for the planned fault, has all extensions that
  the rows need, and speaks HTTP/1.1.
- Checksums, expiration, and URLs of other uploads.
- Whether a client says why it stopped.

Servers:

- Only one request is sent at a time, over HTTP/1.1.
- Servers are not restarted, and only store files on the local disk.
- Whether an expired upload is really removed, because that is a MAY.
- Whether the answer to a refused `PATCH` also has `Upload-Expires`.
- Checksums in trailers, `X-HTTP-Method-Override` with other methods than PATCH, `DELETE` with another version, and
  whether `Tus-Version` is sorted.
- Whether `OPTIONS` names the same extensions and limits when a request has a `Tus-Resumable` header.
- Exact size limits above 10 MB, and problems that need more than 50 kB of data. If the limit of a server is below what
  a row sends (5 bytes to 50 kB), that row is "not tested".
- Without a working creation of uploads, nearly everything is "not tested".

A `HEAD` that is refused because of its version need not have `Cache-Control: no-store`: the server MUST NOT process
such a request, so the rules for `HEAD` do not apply. All other answers to `HEAD` need it, also 404 and 410.

## Add a client or server

Create `implementations/<name>/`, where `<name>` is also the name of the checkout, with two executable scripts:

- `build.sh SOURCE` builds the exported sources in the directory `SOURCE`, and leaves the result there.
- `client.sh SOURCE` runs a client for one upload, and ends when the client has nothing more to do. Or
  `run.sh SOURCE DIR` runs a server, and must not end before it. The tester stops it.

When a script ends or is stopped, all its children are killed.

### Client

The job is in these variables. All are set, and empty if they are not wanted:

| Variable | Meaning |
| --- | --- |
| `ENDPOINT` | URL to create uploads |
| `FILE` | path of the file |
| `UPLOAD_URL` | resume this upload |
| `STORE` | path where the client can remember URLs for the next run. The file does not exist at first. If the client finds the URL of this file there, it must resume |
| `RETRY_DELAYS` | milliseconds to wait before each new attempt, such as `100,200`. Then give up. Empty: do not try again |
| `REQUEST_SIZE` | largest number of bytes in a request |
| `METADATA` | encoded like the query of a URL, such as `filename=a%20b.txt&empty=` |
| `CREATION_WITH_UPLOAD` | `1`: send data in the `POST` |
| `DEFER_LENGTH` | send `Upload-Defer-Length` first. `file`: upload the file. `stream`: upload a stream, without telling the client its length |
| `PARALLEL` | number of partial uploads to join |
| `TERMINATE` | `1`: upload nothing, but remove `UPLOAD_URL` |

The program prints a line for every report of the client to its application, and nothing else, at the moment it comes:
`success URL` with the URL of the upload, or `error`. If the client has no way to do the job, it prints `unsupported`
and does nothing. Messages can go to the standard error. The exit status must be 0, also after an error of the client.

Do not hide or repair anything: if the client reports twice, print two lines, and if it reports nothing, print nothing.

### Server

The server must listen on a free port of `127.0.0.1`, and then print the URL to create uploads, which must be
`http://127.0.0.1:PORT/files`. The `Location` of an upload must be `/files/ID`, or the same with `http://127.0.0.1:PORT`
before it. The ID can have letters, digits, `%XX` and `_.~+=,@:-`, but does not begin with a period. A query may follow.
The tester uses no other URLs. The bytes of a finished upload must be in the ordinary file `DIR/ID`, with the ID as it
is in the URL. An empty upload needs a file, too.

These variables are set. If the server has no such option, ignore them:

| Variable | Meaning |
| --- | --- |
| `MAX_SIZE` | largest upload in bytes. Another limit is fine if `Tus-Max-Size` names it |
| `EXPIRE_MS` | lifetime of unfinished uploads in milliseconds, 0 for no limit |

## Add a check

For servers, add an entry to `rows` in `internal/compat/rows.go`, with the sentences of the protocol that it is about.
Then add a broken server to `defects` in `internal/compat/compat_test.go`, with all rows that must say so.

For clients, add an entry to `clientRows` in `internal/compat/client_rows.go`. The common rules in `judge.go` always
apply. If something must have happened, the entry needs a `check` that says so with `need`. Then add a wrong client to
`clientCases` in `internal/compat/client_test.go`.

## IETF draft

`internal/protocols` and `internal/network` have the start of a client for Resumable Uploads for HTTP, the IETF draft.
Nothing uses it.
