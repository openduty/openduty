# Custom agents: your own check types

OpenDuty's built-in agent runs the built-in check types (HTTP, TCP, TLS, DNS, ping and the rest). If you need something else, such as a vendor protocol, an internal API or a hardware probe, you can write an agent in any language that talks the agent protocol and **declares its own check type**. OpenDuty then shows a form for it, validates what people enter, hands checks of that type to your agent only, and turns the results into incidents the same way as any other check.

OpenDuty executes nothing you declare. A declaration is data: a name, a title, a few labels and a list of options. Everything that actually runs, runs in your agent.

A complete working example is in `examples/custom-agent/`: it declares a `banner` type (connect to a TCP port, read the first line, check it contains some text) and runs it. Its protocol and validation behaviour is covered by tests that start a real core.

## How it works

1. Your agent enrols like any agent (see [agents](agents.md)) and opens the `Connect` stream.
2. In its first `Hello` message it sends `kinds`, a list of declarations. This needs protocol **minor 6**.
3. Core checks each declaration, stores the valid ones for that agent and tells your agent about any it refused in a `Notice`. One bad declaration does not drop the others.
4. In the portal (and the API) the type appears as `custom:<name>`. Creating a check of that type is validated against your declaration.
5. Core sends a `custom:<name>` check only to active agents that declared `<name>`, and, when the check has labels, only to those whose labels match. Other agents never see it.
6. Your agent runs the check and reports a `CheckResult` in a `ResultBatch`, exactly as the built-in agent does. Quorum, confirmation windows, incidents and recovery work unchanged.

Declarations are replaced whenever your agent reconnects: send the full list every time, and send none to withdraw a type (checks of it are then unassigned).

## A declaration

Each entry of `Hello.kinds` is a `KindDeclaration`:

| Field | Meaning |
| --- | --- |
| `name` | Lowercase letters, digits, `-` and `_`, starting with a letter, up to 32 characters. The check type is `custom:<name>`. |
| `title` | Shown in the portal. Required, up to 80 characters. |
| `target_label`, `target_placeholder` | What the check's target is called and an example, for the form. |
| `config_schema_json` | The options, as a JSON object in the schema subset below. Empty means no options. |
| `secrets` | Names of secret values a check of this type may carry (up to 10). |

### The option schema

A deliberately small subset of JSON Schema, so core can validate it, draw a form from it and cap its cost:

```json
{
  "type": "object",
  "properties": {
    "expect": { "type": "string", "title": "Banner contains", "minLength": 1, "maxLength": 200 },
    "read_timeout_ms": { "type": "integer", "title": "Read timeout (ms)", "minimum": 100, "maximum": 10000, "default": 2000 }
  },
  "required": ["expect"]
}
```

- The top level is an object with `properties` and optionally `required`. Nothing else is accepted there.
- Each property has a `type` of `string`, `integer`, `number` or `boolean`, and optionally `title`, `description`, `enum`, `default`, `minimum` and `maximum` (numbers), `minLength` and `maxLength` (strings, up to 4096).
- At most 20 properties, property names in lowercase letters, digits and `_`, at most 50 enum values, and the whole schema at most 8 KiB.
- Nested objects, arrays, `$ref`, `pattern`, `oneOf` and the rest are refused, with a message naming what was not supported. Use several flat options instead.

Checks are validated against it when they are created or their options are changed: unknown options, missing required ones, wrong types, values out of range or length, and values outside an enum are all refused with the reason. The portal draws one control per option (a menu for an `enum`, a checkbox for a boolean, a number box for numbers) and checks the same rules before sending.

## Secrets

Names listed in `secrets` become password fields on the check form. They are stored encrypted (the same way as the built-in credentials, so the server needs its secrets key), never shown again, and sent **only to agents that declared the type and match the check's labels**. They arrive inside `config_json` as `secret_vars`, an object of name to value. A check can carry only names its type declares.

## What a declaration cannot do

- It cannot change a built-in type. Its type is always `custom:<name>`, a different namespace, so declaring `http` creates `custom:http` and leaves HTTP checks alone.
- It cannot make core run, fetch or connect to anything.
- It cannot reach checks of other organizations: declarations are stored per agent and per organization, behind the same row-level isolation as everything else.
- It cannot run from hosted locations; custom types run on your own agents only.

## Turning it off

An organization admin can turn custom types off on the Agents page (or `PUT /api/v1/custom-kinds/settings` with `{"enabled": false}`). While off, declarations are ignored, no custom check is handed to any agent, and new ones are refused. Existing checks and declarations are kept, and run again when it is turned back on.

## API

- `GET /api/v1/custom-kinds` lists the types your active agents offer, with their schema and how many agents offer each, and whether custom types are enabled.
- Create a check with `POST /api/v1/checks` and `"kind": "custom:<name>"`, a `target`, a `config` that satisfies the schema, optional `agent_selector` labels, and optional `secrets.vars` under declared names.

## Writing an agent

Start from `examples/custom-agent/banner/banner.go`. The parts that matter:

- Send `Hello` with `protocol_minor` 6 or higher and your `kinds`.
- Core sends the full current set of assignments each time it changes; stop checks that are gone and restart ones whose `version` changed.
- Core rotates the session token on every connection and sends the next one in a `Session` message. Keep it: the previous one only stays valid for two minutes.
- Report every run, successes included. A check that goes quiet is flagged like any other.
- The built-in agent also buffers results while offline and reports gaps; a custom agent should too if it needs to survive outages without losing history (see the protocol comments in `proto/agent/v1/agent.proto`).

The protocol only ever grows (new fields, never removed or renumbered), and core accepts agents up to two minors behind, so an agent written against minor 6 keeps working.
