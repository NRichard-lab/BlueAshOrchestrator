# Local Models

Local Models (`local-models`) runs in Chat using the ACP runner built into
Orchestrator. See [Local model endpoints](../local-providers.md#local-models)
for servers, per-endpoint keys, model selection, and capability sources.

In Settings, open Local models to see detected capabilities, select a default
model and instructions level, and manage write-only endpoint keys. Chat can
show a loading hint when the Ollama model is still unloaded at the start of a
turn. Models without tool support can hold a text conversation.

A Chat switch carries the previous conversation as handoff context. The model
receives it with the next user-started turn, including when standing instructions
are set to none. An in-place switch from a terminal to Local Models is unavailable.

Read, list, and search stay within the workspace. Write and edit depend on the
session permission mode. Shell remains unavailable in all modes. Model discovery,
Settings, and switching without a message use metadata or stored state.

## ACP runner

```bash
ao local-agent acp --model ollama/qwen3:8b
```

This command serves ACP over stdin and stdout. It expects an ACP client; it has
no command-line prompt option. Pass `--no-tools` to suppress workspace tools.
`--instructions-file` supplies the standard instructions and any handoff context
for a managed session. No generation occurs until the client delivers a
user-started prompt.
