# Codex

asz assembles conversations from the threads Codex writes on this machine. It reads Codex's own
files. Codex needs no setting, no hook and no plugin.

## Turn the adapter on

`codex-local` is on by default. It reads Codex's home: `CODEX_HOME`, or `~/.codex` when that is not
set. To read another directory, or to change which sessions are collected, set it in `asz.yaml`:

```yaml
adapters:
  - name: codex-local
    enabled: true
    source_root: ""
    include: []
    exclude:
      - /private/tmp/**
```

A file that lists `adapters` replaces the whole default list, so list every adapter you want. See
[Configuration](configuration.md#the-codex-adapter).

## Check what it sees

```sh
asz sources
```

```text
codex root : /Users/me/.codex
not read   : 640 thread file(s) Codex compressed; it compresses a file not written for seven days, and writes it back when the thread is taken up again

SESSION                               THREADS  DIRECTORY
01a00000-0000-7000-8000-000000000001  9        /Users/me/project
```

A session is the thread a person started and every thread Codex started under it. The directory is
where that first thread started.

## Collect

```sh
asz server
```

The page lists each Codex session as a conversation, named by the name Codex gave its first thread.
Until Codex has named it, the conversation is named by the first line of what you first typed, as in
Codex's own list.

## Supported versions

| Codex | Versions | Collected |
| --- | --- | --- |
| `codex exec`, the terminal and `codex review` | 0.180 | yes |
| a later Codex | not measured | yes, as 0.180 |
| Codex before 0.180 | 0.145 to 0.174 measured | no; the thread's file is counted, and asz says so |

A thread's header names the Codex that began its file, and that is the version asz goes by. A
thread an earlier Codex began is not read, also after Codex 0.180 took it up again.

Measured on one macOS machine: for Codex 0.180, 24 thread files of 12 sessions, and for Codex 0.145
to 0.174, 754 thread files holding 167,362 records. What was measured, and what
Codex's code holds that was not, is on the [Codex adapter](../adapters/codex.md) page.

## Limits

- Codex compresses a thread's file seven days after its last record, and asz does not read a
  compressed file. So asz collects a thread while it is in use and for seven days after. Start asz
  before the history you want is that old. On the measured machine 752 of 754 files were compressed.
- A conversation a person archived is not collected, nor are the threads it started.
- No token metric is derived for Codex. The token counts of each response are collected, and no
  record ties a response to the steps it produced.
- The model's reasoning is collected as its summary, when the provider gave one. The thought itself
  is encrypted.
- A thread Codex starts by itself to review a step is collected as a stream of its session. Nothing
  says which step it reviewed.
- A thread that Codex before 0.180 began is not collected, nor are the threads it started.

What each Codex record becomes is on the [Codex adapter](../adapters/codex.md) page.
