# Local model endpoints

Orchestrator discovers model servers on this machine and stores other addresses you add.

| Harness | Session type | Setup |
| --- | --- | --- |
| **Local Models** (`local-models`) | Chat | Built-in runner. Select any discovered chat model or set a default. |
| **Local (OpenCode)** (`local`) | Chat or terminal | OpenCode 2 with one linked endpoint and model. |

```bash
ao local-provider ls                                   # probe and list
ao local-provider ls --json                            # same, machine-readable
ao local-provider add <name> <base-url> [--kind ...]   # name another endpoint
ao local-provider rm <name>                            # forget one
```

## What is probed without being configured

| Name        | Address                  | Route asked     |
| ----------- | ------------------------ | --------------- |
| `ollama`    | `http://127.0.0.1:11434` | `/api/tags`     |
| `llama.cpp` | `http://127.0.0.1:8080`  | `/v1/models`    |

Both are loopback. A local engine normally binds `127.0.0.1`, and probing
anything else by default would have Orchestrator reaching across your network
without being asked. An engine that is not running is reported as unreachable
with the reason — that is the ordinary case, not an error.

### Moving the built-in llama.cpp address

Port 8080 is a popular one, so llama.cpp's server often ends up somewhere else.
Two environment variables move the built-in `llama.cpp` endpoint without adding
a second, differently named one:

| Variable           | Value                                         | Result                          |
| ------------------ | --------------------------------------------- | ------------------------------- |
| `AO_LLAMACPP_PORT` | a port, `1`–`65535`                           | `http://127.0.0.1:<port>`       |
| `AO_LLAMACPP_URL`  | a base URL, as given to `local-provider add`  | that URL, trailing `/` removed  |

```bash
AO_LLAMACPP_PORT=9090 ao local-provider ls
AO_LLAMACPP_URL=http://localhost:9090 ao local-provider ls
```

- `AO_LLAMACPP_URL` wins when both are set. With neither, the address is
  `http://127.0.0.1:8080`.
- `AO_LLAMACPP_URL` may name another host or an `https://` gateway. Setting it
  is you asking for that address to be probed, so the loopback-only default no
  longer applies to it; use it only for a network you trust.
- A value that cannot be used (a port out of range, a URL without `http://`, a
  URL with a query) is skipped: the next choice in the list above is used and
  `ao local-provider ls` prints a warning on stderr saying which variable was
  ignored and why.
- The address is the same everywhere it appears: the probe, the `llama.cpp`
  preset in Settings → Local models, and a Local harness link to `llama.cpp`,
  which follows the endpoint by name.

The variables are read by whichever process does the probing. `ao
local-provider` reads its own environment; Settings and the Local harness use
the daemon's, so set them where the daemon (or the desktop app that starts it)
is launched, and restart it after a change.

## Naming another endpoint

Anything else serving models gets added by hand: a non-default port, LM Studio,
vLLM, a gateway, or a vendor's own local server.

```bash
ao local-provider add studio http://127.0.0.1:1234
ao local-provider add bionic http://127.0.0.1:9000
ao local-provider add remote-ollama http://10.0.0.5:11434 --kind ollama
```

`--kind` picks the request shape:

- `openai-compatible` (the default) asks `GET <base-url>/v1/models`.
- `ollama` asks `GET <base-url>/api/tags`.

Named endpoints are stored in `local-providers.json` under the Orchestrator data
directory (`AO_DATA_DIR`, default `~/.ao/data`). Built-ins are never written
there, and a stored endpoint pointing at a built-in's address is listed once.

### Unverified compatibility

`openai-compatible` is a de-facto interface, not a standard, and Orchestrator
has **not** verified any particular vendor against it. Discovery is honest about
this rather than claiming support:

- an endpoint that answers `/v1/models` with a model list is listed with its
  models;
- one that answers with something else is listed as unreachable, quoting what it
  actually said, which is how a wrong `--kind` or a wrong URL shows up.

**Bionic** (the LM Studio agent app) is supported only in this generic sense: it
is a name you can give an OpenAI-compatible address, typically
`http://127.0.0.1:1234` after enabling its Local Model API. Its protocol has
not been specially verified against Orchestrator, and nothing is hard-coded for
it beyond a Settings preset. If `ao local-provider ls` (or Settings → Local
models) shows it up with models, the `/v1/models` route works; if it reports
something else, that is the server's own answer and the endpoint needs a
different base URL or kind.

LAN and other non-loopback addresses are never probed until you add them. Only
use addresses on a network you trust.

## Local Models

See the [harness guide](harnesses/local-models.md) for Chat switching and the ACP runner.

Pick **Local Models** in the Chat harness picker, then select an endpoint and model.
The model ID has the form `<endpoint>/<model>`. Names that contain slashes keep them
after the endpoint prefix. Embedding models appear only in the `models --all` list.

```bash
ao local-provider models
ao local-provider models --all
ao local-provider inspect ollama/qwen3:8b
ao local-provider use ollama/qwen3:8b
ao local-provider instructions compact
ao local-provider status
```

Use `standard` for the full session instructions, `compact` for the default short
coding-assistant instructions, or `none` to omit standing instructions.

For an endpoint that needs a bearer key, pipe it to
`ao local-provider key <endpoint>` on stdin. Clear it with
`ao local-provider key <endpoint> --clear`. Orchestrator stores the key in
`local-models.json` under its data directory and sends it on metadata and
generation requests to that endpoint. Inspect and status output omit the key.

Per-model overrides in `local-models.json` take priority over observations and
server metadata. For example, use the following entry to limit the context budget
for this model.

```json
{
  "models": {
    "ollama/qwen3:8b": { "context": 32768 }
  }
}
```

Supported override fields are `context`, `tools`, `thinking`, and `vision`.
An unloaded Ollama model may report its maximum context, so use a context
override when that allocation exceeds the memory you want to commit.

A model with tool support can read files, list by glob, search for text, write
files, and make exact text replacements in the session workspace. Default
permissions ask before each write or edit. Accept-edits, auto, and bypass
allow those mutations according to the session permission mode. Shell commands
are unavailable in every mode because the runner has no workspace-confined
shell execution. Models without tool support can still chat.

Only a turn you start sends a prompt to a model. Probing, opening or restoring
a session, and checking capabilities use metadata or stored state. Follow-up
requests in a tool loop belong to the turn you started. When older tool output
is trimmed from the model context, Chat reports it. Type `/compact` to ask the
model for a summary to use in later turns.

**Configured (unverified)** means the endpoint answers and lists a chat model.
A model with a reported digest becomes **configured (verified)** after it
completes a user turn for that digest. Pulling a revision with a new digest
resets verification for the current model. Endpoints without a reported
digest remain unverified. The report shows the latest reported token totals
per conversation with zero model cost.

## Local (OpenCode)

Discovery alone does not generate tokens. To use a local endpoint as a **worker**:

1. Install **OpenCode 2**. This harness uses OpenCode workspace tools and permission modes.
2. In Settings → Local models, choose an endpoint and a discovered (or supported
   manual) model, then **Link Local worker**. An optional API key is stored only
   in `local-harness.json` under the data directory (mode `0600` on Unix) and is
   never returned by the list API or written to logs.
3. Select **Local (OpenCode)** in a project worker picker or new-session picker.

At launch, Orchestrator injects an OpenAI-compatible provider (`ao-local`) into
OpenCode’s config with the linked `baseURL` and model. Normal coding turns then
call that endpoint’s `/v1/chat/completions` (including tool calls). Project
permission modes (`default`, `accept-edits`, `auto`, `bypass-permissions`) map to
OpenCode’s existing controls.

Capabilities, stated honestly:

- **Requires** OpenCode 2 on PATH (or a managed install AO can resolve).
- **Requires** a linked endpoint + model; until linked, Local is not authorized
  for launch.
- **Tools** are OpenCode’s workspace-scoped tools under AO’s permission modes.
- **Compatibility** of a given Ollama / llama.cpp / LM Studio / Bionic build is
  whatever that server’s OpenAI-compatible surface actually implements.

## What discovery does and does not do

Discovery is read-only: it asks an endpoint what it serves and never sends a
prompt. Discovery starts by listing models.

| Kind | Probe |
| --- | --- |
| `ollama` | `GET <base-url>/api/tags` |
| `openai-compatible` | `GET <base-url>/v1/models` |

Capability details are read from metadata routes, including Ollama's
`/api/show` and `/api/ps`, LM Studio's `/api/v0/models`, and llama.cpp's
`/props` when available.

During user turns, Local Models uses Ollama's `/api/chat` or an
OpenAI-compatible `/v1/chat/completions`. Local (OpenCode) calls
`/v1/chat/completions` on the linked endpoint. Other harnesses may still
read `OLLAMA_API_BASE` / `OPENAI_BASE_URL` if you copy those from Settings; that
env-copy path remains available but is not required for Local once linked.
