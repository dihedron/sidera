# The requests that an operation made

Status: approved on 2026-12-30, with the points of section 10, and built the same day, in sidera 0.26.0 and the plugins `openstack` 0.3.0 and `lxd` 0.11.0. Backlog B-76. It follows [sidera-serve-commands.md](sidera-serve-commands.md) (B-75), which shows the commands that ran on a host, and adds to the plugin protocol of [sidera-core-engine.md](sidera-core-engine.md) §9.

## 1. Purpose

An operation of the plugins `lxd` and `openstack` runs on the controller and calls an API. The page of a run says that it changed something, but not what it asked for and what came back. With this, a plugin reports each request that it makes, with the answer, and the page shows both. The same holds for sidera's own `http.get` and `http.request`.

HTTP and gRPC are supported fully: sidera knows their parts, masks them, and shows each as a command that a person can read. Other kinds are added over time.

Not here:

- Plugins that give secrets, send notices or list a fleet. They run outside an operation, and what they exchange is mostly secrets.
- A recording that can be played back. What is masked is gone.

## 2. The protocol

The plugin sends data, and sidera makes the text for people. If each plugin wrote its own `curl` line, each would have to get the quoting and the masking right.

```proto
service Events {
  rpc Emit(EmitRequest) returns (EmitResponse);
  rpc Report(ReportRequest) returns (ReportResponse); // a request that the operation made
}

// RequestType is the kind of a request. It grows: a number is never used again.
enum RequestType {
  REQUEST_TYPE_UNSPECIFIED = 0; // refused
  REQUEST_TYPE_TEXT = 1;        // any other: title and result say it all
  REQUEST_TYPE_HTTP = 2;
  REQUEST_TYPE_GRPC = 3;
}

message ReportRequest {
  string handle = 1;
  RequestType type = 2;
  string title = 3;   // one line: "create server web1"
  string result = 4;  // one line: "202 Accepted"
  int64 duration_ms = 5;
  string error = 6;   // no answer came: refused, timed out
  repeated string secret_fields = 7; // more names to mask, such as adminPass
  bool sign_in = 8;                  // its bodies are not recorded
  oneof details {
    HTTPRequest http = 10;
    GRPCRequest grpc = 11;
    TextRequest text = 12;
  }
}

message HTTPRequest {
  string method = 1;
  string url = 2;
  repeated Header request_headers = 3;
  Body request = 4;
  int32 status = 5; // 0: no answer
  repeated Header response_headers = 6;
  Body response = 7;
}

message GRPCRequest {
  string target = 1;      // host:port
  string method = 2;      // package.Service/Method
  bool client_stream = 3;
  bool server_stream = 4;
  repeated Header request_metadata = 5;
  repeated Body requests = 6;  // the first ones; as JSON
  int64 request_count = 7;     // all of them
  int32 code = 8;              // the gRPC status
  string message = 9;
  repeated Body status_details = 10;
  repeated Header response_metadata = 11; // headers and trailers
  repeated Body responses = 12;
  int64 response_count = 13;
}

message TextRequest { string request = 1; string response = 2; }
message Header { string name = 1; string value = 2; }
message Body {
  string content_type = 1;
  bytes content = 2; // may be cut
  int64 size = 3;    // of the whole
}
```

**Why a type beside `details`.** A plugin may be newer than sidera. An older sidera does not see a `details` that it does not know, but it sees the number of the type, the title and the result, and shows these as a text. So a new type never breaks an older sidera, and `title` and `result` are always required. If the type is known and `details` is missing or of another type, the call is refused.

**Adding a type** takes a number, a message for its details, its rules of masking, its way to be shown, a wrapper in the SDK and the tests of section 9. Candidates are SQL and WinRM. GraphQL and SOAP are HTTP.

## 3. The SDK

A plugin does not fill these messages by hand:

- `sdk.HTTPRecorder{Next: transport}` is an `http.RoundTripper`. It finds the operation in the context of the request, as a client is made once for an endpoint and serves many calls. Request and answer are copied as they are read, up to the limits of section 5, and the report is sent when the body of the answer is closed. A stream is not held up.
- `sdk.GRPCRecorder{}.DialOptions()` gives the client options with interceptors for single calls and for streams. Messages become JSON with `protojson`. Fields that their `.proto` marks with `debug_redact` are masked, and fields of type `bytes` appear by size.
- `ctx.Report(sdk.Text{...})` is for the type `text`.

`openstack` sends all its requests through one transport already. The LXD client takes one through `TransportWrapper`. A command that `lxd` runs in an instance goes over websockets, so the plugin reports it as `text`, with the command and its output.

A plugin in another language calls `Report` itself.

## 4. The event

Each report becomes an event `request`, with the same fields and `type` as a word: `text`, `http`, `grpc`. A type that this sidera does not know is written `unknown:7`.

## 5. Limits

- 16 KiB of each body, as for the output of commands. The JSON is masked first and cut after; a body of more than 1 MiB is not read as JSON, and appears by type and size.
- Of a gRPC stream, the first 10 messages each way, and the number of all.
- Polling: when the same request follows itself and has the same answer, sidera counts it and does not record it again.
- 500 requests for one operation; after that only their number.

## 6. The page

The + of the operation opens the tabs `request` and `response`, beside `command`, `stdout` and `stderr` where an operation has those too. Only the tabs that have something are there. The answer has a tab of its own and not `stdout`: it has a status and headers, and one that says no is an answer too.

Both tabs number the requests alike. HTTP:

```
1  POST https://nova.example.org/v2.1/servers     202 Accepted   0.4 s

   curl -X POST 'https://nova.example.org/v2.1/servers' \
     -H 'Content-Type: application/json' \
     -H "X-Auth-Token: $X_AUTH_TOKEN" \
     -d '{"server": {"name": "web1", "flavorRef": "2"}}'
```

gRPC:

```
2  inventory.v1.Hosts/Create at inventory.example.org:443     OK   0.1 s

   grpcurl -H "authorization: $AUTHORIZATION" \
     -d '{"name": "web1"}' \
     inventory.example.org:443 inventory.v1.Hosts/Create
```

What was masked in a header becomes a variable, so that the line can be read, and used once the person sets it. A line whose body was cut or masked says that it is not complete. The type `text` shows its two texts.

As in B-75, the content is fetched when the row is opened, and a failed operation shows what it had done until then.

## 7. Masking

Sidera masks; a plugin can only add to it. In this order:

1. **Headers and metadata.** Only a list of known harmless names keeps its value: `Accept`, `Content-Type`, `Content-Length`, `Location`, `Retry-After`, `ETag`, `Date`, the numbers of requests (`X-Request-Id`, `X-Openstack-Request-Id`) and the versions of APIs. Every other one appears by name only.
2. **Addresses.** User and password are removed. The values of parameters with a sensitive name are masked, with `*signature*` and `*credential*` beside the usual patterns, and the whole names `sig`, `jwt` and `hmac`, with which stores of files sign the address of a download. The same holds for addresses inside a title, a result, an error and the texts of a body in JSON.
3. **Bodies in JSON, and forms.** Values under a sensitive name (`*password*`, `*token*`, `*secret*`, `*_key`, `*private*`, and `secret_fields`) are masked at any depth.
4. **Other bodies** appear by type and size only.
5. **Signing in.** A request with `sign_in` has no bodies. `openstack` does so for Keystone's tokens.
6. **The redactor** goes over all that is left, as for every event.

## 8. Threat model

| Threat | What is done | What remains |
| --- | --- | --- |
| The answer of an API has a secret that sidera never saw: a token, the password of a new server, a private key | Section 7: headers by a list of what may be shown, bodies by the names of their fields, sign-ins without bodies | A secret under a harmless name, until the plugin declares it. Each plugin's own tests look for the secrets that its API gives |
| A plugin reports a secret in `title`, `result` or `text` | The redactor masks those that are registered | Others. The conformance harness of the SDK runs each operation with marked secrets, and fails if one comes back |
| A plugin reports what it did not do, or leaves something out | Nothing: a plugin is trusted code, pinned by its hash. The page says that the plugin reported it | It is a record for people, not proof |
| A plugin reports for another operation or host | The handle is valid for its call only, as for `Emit`; sidera adds the operation and the host | |
| An API sends HTML, control characters or a quote that breaks out of the `curl` line | Escaped and made visible; every argument is quoted for a shell, and tested with a real one | |
| A very large answer, or thousands of requests | Section 5 | |
| Recording changes what the plugin does | The wrapper passes on every byte and error as it came | Some memory: 1 MiB for each body at most |

If a report cannot be recorded, the operation fails, as with commands: there is no run without its record. The error says that the request itself was made. An operation that is cancelled, or runs out of time, loses the report of the request that was under way: its handle has ended.

## 9. Tests

1. For each type: a report, its event, its masking, and its page.
2. A fuzz target for the masking of bodies and addresses, and for the `curl` and `grpcurl` lines, which a real shell must read back as the same words.
3. The wrappers against a server in the test, HTTP and gRPC: single calls, the four kinds of streams, an error, a cancelled call, an answer that is cut, a body that is never read to its end.
4. A type that sidera does not know; a type and `details` that do not agree.
5. Polling: 300 equal answers leave one event with their number.
6. `sdktest`: marked secrets do not come back.
7. `openstack` against DevStack and `lxd` against the lab: create, change and delete, with a search of the events for the token and for the password of the new server.

No plugin that we have uses gRPC. It is tested with a small plugin of the test suite.

## 10. Decided

1. A type that grows: `text`, `http`, `grpc` now; an older sidera shows a newer type as text.
2. The plugin sends data, and sidera masks it and writes the `curl` and `grpcurl` lines.
3. Tabs `request` and `response`, not `command` and `stdout`.
4. Headers appear by a list of what is harmless, and bodies only as JSON or as a form.
5. An operation fails if its requests cannot be recorded.
6. The order: B-75 first, then this in sidera and its SDK, then new releases of the plugins `openstack` and `lxd`.
