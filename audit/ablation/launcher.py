import json
import os
import subprocess
import sys

exit_path = sys.argv[1]
line = bytearray()
while True:
    byte = os.read(0, 1)
    if not byte or byte == b'\n':
        break
    line += byte
    if len(line) > 1 << 20:
        sys.exit(125)
proc = subprocess.Popen(sys.argv[2:], env=json.loads(line))
code = proc.wait()
with open(exit_path, 'w') as f:
    f.write(str(code))
sys.exit(code if code >= 0 else 128 - code)
