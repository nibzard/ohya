import json
import os
import subprocess
import time
from pathlib import Path

LAUNCHER = Path(__file__).resolve().parent / 'launcher.py'
BASE = [
    'bwrap', '--die-with-parent', '--unshare-pid',
    '--ro-bind', '/usr', '/usr',
    '--symlink', 'usr/bin', '/bin',
    '--symlink', 'usr/lib64', '/lib64',
    '--symlink', 'usr/lib', '/lib',
    '--symlink', 'usr/lib32', '/lib32',
    '--ro-bind', '/etc', '/etc',
    '--ro-bind-try', '/run/systemd/resolve', '/run/systemd/resolve',
    '--proc', '/proc',
    '--dev', '/dev',
    '--tmpfs', '/tmp',
    '--tmpfs', '/var/tmp',
    '--ro-bind', '/dev/null', '/usr/bin/systemd-analyze',
]
CGROUP = Path('/sys/fs/cgroup/user.slice/user-1000.slice/user@1000.service/app.slice')


def cgroup_path(unit):
    r = subprocess.run(['systemctl', '--user', 'show', '-P', 'ControlGroup', unit],
                       stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True)
    rel = r.stdout.strip()
    if not rel or rel == '/':
        return None
    return CGROUP / rel.lstrip('/').split('app.slice/')[-1]


def read_int(path):
    try:
        return int(path.read_text().strip())
    except (OSError, ValueError):
        return None


def read_oom(path):
    try:
        for line in path.read_text().splitlines():
            if line.startswith('oom_kill '):
                return int(line.split()[1])
    except OSError:
        pass
    return None


def run_capped(workdir, name, cap, cmd, env, cwd, binds=(), stdin=None, out=None, err=None,
               timeout=None):
    workdir = Path(workdir)
    workdir.mkdir(parents=True, exist_ok=True)
    in_path = workdir / ('%s.in' % name)
    exit_path = workdir / ('%s.exit' % name)
    for p in (in_path, exit_path):
        if p.exists():
            p.unlink()
    payload = json.dumps(env).encode() + b'\n' + (Path(stdin).read_bytes() if stdin is not None else b'')
    fd = os.open(in_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, 'wb') as f:
        f.write(payload)
    exit_path.write_text('')
    if out is None:
        out = workdir / ('%s.out' % name)
    if err is None:
        err = out
    Path(out).unlink(missing_ok=True)
    args = list(BASE)
    for readonly, src, dst in binds:
        args += ['--ro-bind' if readonly else '--bind', str(src), dst]
    args += [
        '--ro-bind', str(LAUNCHER), '/launcher.py',
        '--bind', str(exit_path), '/abl-exit',
        '--chdir', cwd,
        '--', '/usr/bin/python3', '-I', '/launcher.py', '/abl-exit',
    ] + [str(c) for c in cmd]
    unit = '%s-%d' % (name, int(time.time()))
    props = [
        '-p', 'MemoryMax=' + cap,
        '-p', 'MemorySwapMax=0',
        '-p', 'OOMPolicy=continue',
        '-p', 'KillMode=control-group',
        '-p', 'TasksMax=8192',
        '-p', 'StandardInput=file:' + str(in_path),
        '-p', 'StandardOutput=append:' + str(out),
        '-p', 'StandardError=append:' + str(err),
    ]
    full = ['systemd-run', '--user', '--quiet', '--wait', '--unit', unit] + props + ['--'] + args
    start = time.time()
    proc = subprocess.Popen(full, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    cg = None
    peak = 0
    kills = 0
    timed_out = False
    while True:
        if cg is None:
            cg = cgroup_path(unit)
        if cg is not None:
            v = read_int(cg / 'memory.peak')
            if v and v > peak:
                peak = v
            kills = max(kills, read_oom(cg / 'memory.events') or 0)
        rc = proc.poll()
        if rc is not None:
            break
        if timeout is not None and time.time() - start > timeout:
            timed_out = True
            subprocess.run(['systemctl', '--user', 'kill', '--signal=SIGKILL', unit],
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        time.sleep(1.0)
    _, err = proc.communicate()
    if cg is not None:
        v = read_int(cg / 'memory.peak')
        if v and v > peak:
            peak = v
        kills = max(kills, read_oom(cg / 'memory.events') or 0)
    subprocess.run(['systemctl', '--user', 'reset-failed', unit],
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    text = exit_path.read_text().strip()
    rc = int(text) if text else None
    in_path.unlink(missing_ok=True)
    return {
        'rc': rc,
        'systemd_rc': proc.returncode,
        'systemd_err': err.strip()[-500:],
        'timed_out': timed_out,
        'peak_bytes': peak,
        'seconds': round(time.time() - start, 1),
        'killed': rc is None or rc == 137 or (rc is not None and rc > 128),
        'oom_kills': kills,
        'out': str(out),
        'unit': unit,
    }


def command(name, cap, cmd, workdir, binds=(), cwd='/sandbox', timeout=None, out=None, stdin=None):
    env ={'PATH': '/usr/local/bin:/usr/bin:/bin', 'HOME': '/sandbox/home', 'LANG': 'C.UTF-8',
           'TMPDIR': '/tmp', 'GIT_CONFIG_NOSYSTEM': '1', 'GIT_TERMINAL_PROMPT': '0'}
    return run_capped(workdir, name, cap, cmd, env, cwd, binds=binds, out=out, stdin=stdin,
                      timeout=timeout)
