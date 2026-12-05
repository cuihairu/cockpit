#!/bin/sh
# Xvnc (real VNC server, VncAuth password) + xterm providing the screen content
set -e
Xvnc :0 -rfbport 5900 -geometry 1280x800 -depth 24 \
    -SecurityTypes VncAuth -PasswordFile /root/.vnc/passwd -localhost no &
sleep 1
DISPLAY=:0 xterm -geometry 90x28+60+60 -title guac-accept-vnc &
wait
