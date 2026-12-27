# Recorded by demo/record.sh
Output demo.gif
Set Shell bash
Set FontSize 18
Set Width 1200
Set Height 640
Set Padding 28
Set TypingSpeed 45ms
Set Theme { "name": "recoup", "black": "#12241D", "red": "#FF6B5E", "green": "#7BD88F", "yellow": "#FFB454", "blue": "#7AA2F7", "magenta": "#D8A1FF", "cyan": "#FF8A4C", "white": "#F4F0E6", "brightBlack": "#5B6B63", "brightRed": "#FF6B5E", "brightGreen": "#7BD88F", "brightYellow": "#FFB454", "brightBlue": "#7AA2F7", "brightMagenta": "#D8A1FF", "brightCyan": "#FF8A4C", "brightWhite": "#FFFFFF", "background": "#12241D", "foreground": "#F4F0E6", "selection": "#2B4A3D", "cursor": "#FF5C1A" }
Hide
Type "cd ~/shop && export PS1='$ ' && clear"
Enter
Sleep 500ms
Show
Sleep 600ms
Type "rm -rf src   # oops"
Enter
Sleep 1200ms
Type "recoup"
Enter
Sleep 4s
Type "clear; recoup src/cart.js"
Enter
Sleep 5s
Type "recoup restore src --yes"
Enter
Sleep 1500ms
Type "ls src"
Enter
Sleep 3500ms
