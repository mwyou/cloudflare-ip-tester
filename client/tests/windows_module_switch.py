"""Check the pixels shown after a module switch on a Windows desktop."""

import ctypes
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


if __name__ == "__main__":
    ctypes.windll.user32.SetProcessDPIAware()
    with TemporaryDirectory() as data:
        with subprocess.Popen([str(Path(sys.argv[1]).resolve())],
                              env=dict(os.environ, LOCALAPPDATA=data)) as app:
            hwnd = None
            try:
                hwnd = wait_for(lambda: main_window(app.pid), "client did not open", timeout=20)
                check_switches(hwnd)
            finally:
                if hwnd:
                    gui.PostMessage(hwnd, win.WM_CLOSE, 0, 0)
                try:
                    app.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    app.kill()
    print("WARP and CDN both repaint after switching")
