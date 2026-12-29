"""Native Wayland probes for the private bwrap session in check-gui.py."""
import ctypes as C
import json
from pathlib import Path
import re
import subprocess as sp
import sys
import time


def probe():
    gtk = C.CDLL(sys.argv[1])
    gtk.gtk_init(None, None)
    gtk.gtk_window_new.restype = gtk.gtk_entry_new.restype = C.c_void_p
    win = C.c_void_p(gtk.gtk_window_new(0))
    entry = C.c_void_p(gtk.gtk_entry_new())
    gtk.gtk_window_set_title(win, sys.argv[2].encode() if len(sys.argv) > 2 else b'Input probe')
    gtk.gtk_container_add(win, entry)
    gtk.gtk_widget_show_all(win)
    gtk.gtk_widget_grab_focus(entry)
    gtk.gtk_entry_get_text.restype = C.c_char_p
    last = None
    while True:
        gtk.gtk_main_iteration()
        text = gtk.gtk_entry_get_text(entry)
        if text != last:
            print(text.decode(), flush=True)
            last = text


def exercise(env, start, wait, online, package, adapter, record):
    root = Path(env['HOME'])
    run = Path(env['XDG_RUNTIME_DIR'])
    deny = env['ALMA_GUI_MODE'] == 'wayland-deny'
    cfg = root / 'sway.conf'
    cfg.write_text('xwayland disable\nfocus_follows_mouse no\noutput * mode 1280x800\n' +
                   ('focus_on_window_activation none\nno_focus [title="^Quick Chat$"]\n' if deny else ''))
    start('sway', [env['SWAY'], '-c', cfg])

    def log(name):
        path = root / (name + '.log')
        return path.read_text(errors='replace') if path.exists() else ''

    def msg(*args):
        return json.loads(sp.check_output([Path(env['SWAY']).with_name('swaymsg'), '-r', *args],
                                          env=env, timeout=3))

    def nodes(node):
        yield node
        for child in node.get('nodes', []) + node.get('floating_nodes', []):
            yield from nodes(child)

    def window(title):
        return next((n for n in nodes(msg('-t', 'get_tree')) if n.get('name') == title), {})

    def type_keys(*args):
        sp.run([env['WTYPE'], *args], env=env, check=True, timeout=4)
        time.sleep(.3)

    try:
        env['SWAYSOCK'] = str(wait('private Sway IPC', lambda: next(run.glob('sway-ipc*.sock'), None)))
        env['WAYLAND_DISPLAY'] = wait('Wayland socket', lambda: next((s.name for s in run.glob('wayland-*') if s.is_socket()), None))
        # Keep wl_seat keyboard capability stable across individual keystrokes.
        start('seat', [env['WTYPE'], '-s', '90000'])
        time.sleep(.3)
        env['WAYLAND_DEBUG'] = 'client'
        gui = start('desktop', [package/'bin/alma-desktop'])
        del env['WAYLAND_DEBUG']
        first = wait('native desktop authenticated', online, 25)
        wait('native Alma toplevel', lambda: any(n.get('pid') == gui.pid and n.get('shell') == 'xdg_shell' for n in nodes(msg('-t', 'get_tree'))))
        gtk = next(Path('/nix/store').glob('*-gtk+3-*/lib/libgtk-3.so.0'))
        start('probe', [sys.executable, __file__, gtk])
        wait('external focus', lambda: window('Input probe').get('focused'))
        type_keys('-k', 'a')
        wait('external input', lambda: log('probe').strip() == 'a')
        a = adapter()
        a.ask(2, 'A', 45)
        if deny:
            panel = wait('ordinary Quick Chat window', lambda: window('Quick Chat'))
            assert not panel['focused'] and panel['pid'] == gui.pid
            type_keys('-k', '1', '-k', 'Return')
            wait('denied activation kept input external', lambda: log('probe').strip().endswith('a1'))
            a.ping(3)
            assert msg('[con_id=%d] focus' % panel['id'])[0]['success']
            wait('manual compositor focus', lambda: window('Quick Chat').get('focused'))
        else:
            wait('layer keyboard requested', lambda: 'set_keyboard_interactivity(1)' in log('desktop'))
            time.sleep(.6)
        type_keys('-k', '1', '-s', '150', '-k', 'Return')
        a.expect(2, 'answered', ['A'], 5)
        print('PASS keyboard answer', flush=True)
        wait('external focus restored', lambda: window('Input probe').get('focused'))
        type_keys('-k', 'b')
        assert log('probe').strip().splitlines()[-1] == ('a1b' if deny else 'ab')
        print('PASS external input after answer', flush=True)
        if deny:
            # A deliberate switch to a third surface must survive queue drain.
            wait('first panel unmapped', lambda: not window('Quick Chat'))
            a.ask(4, 'C', 45)
            pending = wait('second panel', lambda: window('Quick Chat'))
            assert msg('[con_id=%d] focus' % pending['id'])[0]['success']
            wait('second manual focus', lambda: window('Quick Chat').get('focused'))
            start('other', [sys.executable, __file__, gtk, 'Other app'])
            wait('user switched away', lambda: window('Other app').get('focused'))
            a.send('notifications/cancelled', {'requestId': 4})
            a.ping(5, cancelled=4)
            wait('cancelled panel gone', lambda: not window('Quick Chat'))
            type_keys('-k', 'c')
            wait('new target retained input', lambda: log('other').strip() == 'c')
        assert online() == first, 'lease changed while desktop was alive'
        print('PASS same lease through the entire interaction', flush=True)
        gui.kill()
        gui.wait()
        wait('lease revoked', lambda: not record.exists())
        start('reopened', [package/'bin/alma-desktop'])
        assert wait('new desktop authenticated', online, 25) != first
    except Exception:
        print('discovery present', record.exists(), flush=True)
        print('surface trace', [line[:125] for line in log('desktop').splitlines() if re.search(r'wl_keyboard.*(enter|leave)|set_title.*Quick Chat|xdg_toplevel.*destroy', line)][-15:])
        for name in ('sway', 'desktop', 'probe'):
            print(name, [line[:160] for line in log(name).splitlines() if re.search('failed|error|cannot|panic|layer_surface|wl_keyboard.*enter', line, re.I) and not re.search('token|secret|cookie|auth|password', line, re.I)][-8:])
        raise


if __name__ == '__main__':
    probe()
