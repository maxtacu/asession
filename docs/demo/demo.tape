# Renders docs/demo/picker.png from fake sessions. From the repo root:
#   go build -o bin/asession ./cmd/asession && vhs docs/demo/demo.tape
Output "/tmp/asession-demo.gif"

Require ./bin/asession

Set Shell bash
Set FontSize 16
Set Width 2400
Set Height 420
Set Padding 24
Set Theme "Catppuccin Mocha"
Set WindowBar Colorful

Hide
Type "docs/demo/seed.sh /tmp/asession-demo && export HOME=/tmp/asession-demo CLAUDE_CONFIG_DIR= CODEX_HOME= && clear"
Enter
Show

Type "./bin/asession"
Enter
Sleep 2s
Down
Sleep 1s
Screenshot docs/demo/picker.png
Sleep 500ms
Type "q"
