# yterm

Share your terminal session in the browser through a
[yonder](https://github.com/vloothuis/yonder) relay. The terminal is rendered
with [ghostty-web](https://github.com/coder/ghostty-web) (libghostty compiled
to WASM).

## Try it

Start a relay:

```bash
go run github.com/vloothuis/yonder/cmd/yonder-relay@main -token dev
```

Start a shared shell:

```bash
YONDER_TOKEN=dev go run github.com/vloothuis/yterm@main --write
```

Open the printed `http://<id>.share.localhost:8787/#c=…` link and press `y` in
the terminal to let the viewer in.

## How it works

yterm starts `$SHELL` in a pseudo-terminal, attaches your terminal to it in raw
mode and shares it. Browsers get the same session through a WebSocket: binary
frames carry output and input, text frames carry the terminal size. The browser
follows your terminal's size. New viewers get the last 256 KB of output
replayed after a reset.

Viewers are read-only by default. `--approve` asks before each viewer gets in.
`--write` lets them type and always turns on approval. Approval prompts appear
on the terminal's bottom line and take the next key: `y` allows, anything else
denies. Each yterm is one share, so several run side by side. The share ends
when the shell exits.

yterm removes `YONDER_TOKEN` from the shell's environment, because viewers
watch the shell. Approval prompts show the viewer's address first and the
browser name quoted after `UA:`, with control and format characters removed.
Each prompt takes one key, and keys pressed in the first 300 ms after a prompt
appears still go to the shell.

| Flag | Default | Meaning |
| --- | --- | --- |
| `-relay` | `$YONDER_RELAY` or `http://localhost:8787` | Relay URL |
| `-token` | `$YONDER_TOKEN` | Relay token. Prefer the variable: viewers can see the command line with `ps` |
| `-approve` | off | Ask before each viewer gets in |
| `-write` | off | Let viewers type |
| `-copy` | off | Copy the link to the clipboard |

## License

MIT. `web/vendor` holds ghostty-web, MIT licensed by Coder; see
`web/vendor/LICENSE`.
