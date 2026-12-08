"""Exercise module painting, caption hit targets and dropdowns on a Windows desktop."""

import ctypes
from ctypes import wintypes
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

import win32con as win
import win32gui as gui
import win32process


def wait_for(check, description, timeout=5):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(0.025)
    raise AssertionError(description)


def main_window(pid):
    matches = []

    def visit(hwnd, _):
        if (win32process.GetWindowThreadProcessId(hwnd)[1] == pid
                and "Walk_MainWindow" in gui.GetClassName(hwnd) and gui.IsWindowVisible(hwnd)):
            matches.append(hwnd)

    gui.EnumWindows(visit, None)
    return next(iter(matches), None)


def displayed_pixels(hwnd, rect):
    # PrintWindow or an invalidate here would repaint the stale page and mask the bug.
    left, top, right, bottom = rect
    x, y, _, _ = gui.GetWindowRect(hwnd)
    width, height = right - left, bottom - top
    handle = gui.GetWindowDC(hwnd)
    buffer = gui.CreateCompatibleDC(handle)
    bitmap = gui.CreateCompatibleBitmap(handle, width, height)
    previous = gui.SelectObject(buffer, bitmap)
    try:
        gui.BitBlt(buffer, 0, 0, width, height, handle, left - x, top - y, win.SRCCOPY)
        return tuple(gui.GetPixel(buffer, col, row) for row in range(0, height, 2)
                     for col in range(0, width, 2))
    finally:
        gui.SelectObject(buffer, previous)
        gui.DeleteObject(bitmap)
        gui.DeleteDC(buffer)
        gui.ReleaseDC(hwnd, handle)


def check_switches(hwnd):
    controls = {}
    gui.EnumChildWindows(hwnd, lambda h, _: controls.update({gui.GetWindowText(h): h}), None)
    tabs = [controls["WARP"], controls["CDN"]]
    headers = [controls["连接设置"], controls["测速设置"]]
    wait_for(lambda: gui.GetWindowRect(headers[0])[2] > gui.GetWindowRect(headers[0])[0],
             "WARP header was never laid out")
    # Both pages put their settings title at the top left. Use the first
    # title's native rectangle so this test works across font and DPI settings.
    rect = gui.GetWindowRect(headers[0])
    expected = []
    for i in (0, 1):
        gui.SendMessageTimeout(tabs[i], win.BM_CLICK, 0, 0, win.SMTO_ABORTIFHUNG, 2000)
        wait_for(lambda: gui.IsWindowVisible(headers[i]) and gui.GetWindowRect(headers[i])[2] >
                 gui.GetWindowRect(headers[i])[0], "reference page did not open")
        gui.RedrawWindow(hwnd, None, 0, win.RDW_INVALIDATE | win.RDW_ERASE |
                         win.RDW_ALLCHILDREN | win.RDW_UPDATENOW)
        expected.append(displayed_pixels(hwnd, rect))
    assert expected[0] != expected[1], "could not distinguish WARP and CDN on the desktop"

    for i in (0, 1, 0, 1):
        gui.SendMessageTimeout(tabs[i], win.BM_CLICK, 0, 0, win.SMTO_ABORTIFHUNG, 2000)
        assert gui.IsWindowVisible(headers[i]) and not gui.IsWindowVisible(headers[1 - i])
        assert gui.GetWindowLong(tabs[i], win.GWL_STYLE) & win.WS_TABSTOP
        wait_for(lambda: displayed_pixels(hwnd, rect) == expected[i],
                 f"{gui.GetWindowText(tabs[i])} selected but its settings title was not painted")


def check_title_bar(hwnd):
    buttons = {}
    gui.EnumChildWindows(hwnd, lambda h, _: buttons.update({gui.GetWindowText(h): h})
                         if gui.GetClassName(h) == "Button" else None, None)
    first = gui.GetWindowRect(buttons["WARP"])
    last = gui.GetWindowRect(buttons["CDN"])
    menu = gui.GetWindowRect(buttons["菜单"])
    left = gui.GetWindowRect(hwnd)[0]
    mid_y = (first[1] + first[3]) // 2
    for x in (first[0] - (first[0] - left) // 4, (last[2] + menu[0]) // 2):
        for y in (mid_y, mid_y - (first[3] - first[1]) // 3, mid_y + (first[3] - first[1]) // 3):
            point = (x & 0xffff) | ((y & 0xffff) << 16)
            target = hwnd
            assert gui.SendMessage(hwnd, win.WM_NCHITTEST, 0, point) == win.HTCAPTION
            # Walk's label wraps a native STATIC. Windows consults the deepest
            # child first, even when the point is beyond the visible text.
            while True:
                child = gui.ChildWindowFromPointEx(target, gui.ScreenToClient(target, (x, y)),
                                                   win.CWP_SKIPINVISIBLE | win.CWP_SKIPDISABLED)
                if not child or child == target:
                    break
                assert gui.SendMessage(child, win.WM_NCHITTEST, 0, point) == win.HTTRANSPARENT, (
                    f"{gui.GetClassName(child)} intercepted a caption drag at {(x, y)}")
                target = child


def check_dropdown(hwnd):
    user32 = ctypes.windll.user32
    user32.GetWindowDpiAwarenessContext.restype = wintypes.HANDLE
    user32.AreDpiAwarenessContextsEqual.argtypes = [wintypes.HANDLE, wintypes.HANDLE]
    assert user32.AreDpiAwarenessContextsEqual(user32.GetWindowDpiAwarenessContext(hwnd), -4), (
        "native window did not opt in to per-monitor DPI v2")
    combos = []
    gui.EnumChildWindows(hwnd, lambda h, _: combos.append(h)
                         if gui.GetClassName(h) == "ComboBox" and gui.IsWindowVisible(h) else None, None)
    combo = combos[0]

    class LogFont(ctypes.Structure):
        _fields_ = [(name, wintypes.LONG) for name in ("height", "width", "angle", "orientation", "weight")]
        _fields_ += [(name, wintypes.BYTE) for name in ("italic", "underline", "strike", "charset",
                                                        "precision", "clip", "quality", "pitch")]
        _fields_ += [("face", wintypes.WCHAR * 32)]

    font = LogFont()
    handle = gui.SendMessage(combo, win.WM_GETFONT, 0, 0)
    assert ctypes.windll.gdi32.GetObjectW(handle, ctypes.sizeof(font), ctypes.byref(font))
    dpi = user32.GetDpiForWindow(combo)
    assert font.quality == 4 and -font.height == (11 * dpi + 36) // 72, (
        f"unexpected default dropdown font at {dpi} DPI: {font.face}, {font.height}, {font.quality}")

    class ComboBoxInfo(ctypes.Structure):
        _fields_ = [("size", wintypes.DWORD), ("item", wintypes.RECT), ("button", wintypes.RECT),
                    ("state", wintypes.DWORD), ("combo", wintypes.HWND), ("edit", wintypes.HWND),
                    ("popup", wintypes.HWND)]

    info = ComboBoxInfo()
    info.size = ctypes.sizeof(info)
    assert user32.GetComboBoxInfo(combo, ctypes.byref(info))
    gui.SendMessage(combo, win.CB_SHOWDROPDOWN, 1, 0)
    popup = info.popup
    try:
        wait_for(lambda: gui.IsWindowVisible(popup), "protocol list did not open")
        height = gui.SendMessage(combo, win.CB_GETITEMHEIGHT, 0, 0)
        assert height == (32 * user32.GetDpiForWindow(combo) + 48) // 96
        left, top, right, _ = gui.GetWindowRect(popup)
        blank = (right - 22, top + height, right - 10, top + 2 * height)
        base = 224 | (229 << 8) | (236 << 16)
        wait_for(lambda: displayed_pixels(popup, blank).count(base) > 10,
                 "protocol list did not use the window surface color")
    finally:
        gui.SendMessage(combo, win.CB_SHOWDROPDOWN, 0, 0)


if __name__ == "__main__":
    ctypes.windll.user32.SetProcessDpiAwarenessContext(ctypes.c_void_p(-4))
    with TemporaryDirectory() as data:
        with subprocess.Popen([str(Path(sys.argv[1]).resolve())],
                              env=dict(os.environ, LOCALAPPDATA=data)) as app:
            hwnd = None
            try:
                hwnd = wait_for(lambda: main_window(app.pid), "client did not open", timeout=20)
                check_switches(hwnd)
                check_title_bar(hwnd)
                check_dropdown(hwnd)
            finally:
                if hwnd:
                    gui.PostMessage(hwnd, win.WM_CLOSE, 0, 0)
                try:
                    app.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    app.kill()
    print("Module switching, native caption hit testing, DPI mode and dropdown colors passed")
