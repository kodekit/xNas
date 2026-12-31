#!/usr/bin/env python3
"""Attach or remove a test disk: qmp.py SOCKET unplug|plug DISK [SERIAL]"""
import json
import socket
import sys
import time

path, action, disk = sys.argv[1:4]
sock = socket.socket(socket.AF_UNIX)
sock.connect(path)
f = sock.makefile("rw")


def call(cmd, **args):
    f.write(json.dumps({"execute": cmd, "arguments": args}) + "\n")
    f.flush()
    while True:
        r = json.loads(f.readline())
        if "return" in r or "error" in r:
            return r


f.readline()
call("qmp_capabilities")
for _ in range(40):
    if action == "unplug":
        r = call("device_del", id="dev-" + disk)
        time.sleep(0.5)
        if "error" in r and r["error"]["class"] == "DeviceNotFound":
            sys.exit(0)
    else:
        serial = sys.argv[4] if len(sys.argv) > 4 else disk
        r = call("device_add", driver="scsi-hd", bus="scsi0.0", drive=disk, id="dev-" + disk, serial=serial)
        if "error" not in r:
            sys.exit(0)
        time.sleep(0.5)
sys.exit(f"{action} {disk}: {r}")
