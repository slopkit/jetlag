# Renders assets/demo.gif. Needs jetlag on PATH (Linux x86-64).
# vhs assets/demo.tape
Output assets/demo.gif
Set Shell bash
Set FontSize 16
Set Width 1000
Set Height 400
Set Padding 24
Set TypingSpeed 35ms
Set Theme "Catppuccin Mocha"

Hide
Type "export PS1='$ ' && clear"
Enter
Show

Type "date -u"
Enter
Sleep 800ms
Type "jetlag run --offset 30d -- date -u"
Enter
Sleep 1500ms
Type "jetlag run --at 2030-01-01T00:00:00Z --freeze -- sh -c 'date -u; sleep 2; date -u'"
Enter
Sleep 4s
Type "date -u"
Enter
Sleep 3s
