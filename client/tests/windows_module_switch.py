"""Exercise module painting, caption hit targets and dropdowns on a Windows desktop."""

import ctypes
from ctypes import wintypes
import json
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


def displayed_pixels(hwnd, rect, step=2):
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
        return tuple(gui.GetPixel(buffer, col, row) for row in range(0, height, step)
                     for col in range(0, width, step))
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
    assert font.face in ("Source Han Sans CN VF Medium", "思源黑体 CN VF Medium"), font.face
    assert (font.quality, -font.height) == (win.DEFAULT_QUALITY, (11 * dpi + 36) // 72), (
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


def check_status_indicator(hwnd):
    labels = []
    gui.EnumChildWindows(hwnd, lambda h, _: labels.append(h)
                         if gui.IsWindowVisible(h) and gui.GetClassName(h) == "Static"
                         and gui.GetWindowText(h) == "就绪" else None, None)
    assert len(labels) == 1, "expected one visible ready status"
    caption = gui.GetParent(labels[0])
    row = gui.GetParent(caption)
    marker = gui.GetWindow(row, win.GW_CHILD)
    if marker == caption:
        marker = gui.GetWindow(marker, win.GW_HWNDNEXT)

    def sample():
        rect = gui.GetWindowRect(marker)
        width, height = rect[2] - rect[0], rect[3] - rect[1]
        if min(width, height) <= 0:
            return None
        pixels = displayed_pixels(hwnd, rect, step=1)
        # COLORREF is 0x00BBGGRR. Measure the purple indicator on the actual window.
        ink = {(i % width, i // width) for i, color in enumerate(pixels)
               if ((color >> 16) & 255) - max(color & 255, (color >> 8) & 255) > 48}
        if ink:
            return rect, ink, len(set(pixels))

    rect, ink, colors = wait_for(sample, "status indicator was never painted")
    xs, ys = zip(*ink)
    left, right, top, bottom = min(xs), max(xs), min(ys), max(ys)
    assert 0 < left <= right < rect[2] - rect[0] - 1 and 0 < top <= bottom < rect[3] - rect[1] - 1, (
        f"status indicator touches its clip edge: {(left, top, right, bottom)} in {rect}")
    assert abs((right - left) - (bottom - top)) <= 1, "status indicator was flattened"
    assert (left, top) not in ink and ((left + right) // 2, (top + bottom) // 2) in ink
    assert colors > 2, "status indicator lost its antialiased edge"
    for mirror in ({(left + right - x, y) for x, y in ink}, {(x, top + bottom - y) for x, y in ink}):
        assert len(ink ^ mirror) <= max(2, len(ink) // 10), "status indicator lost a rounded edge"
    assert gui.GetWindowRect(labels[0])[0] > rect[2], "status text overlaps the indicator"


def check_candidate_editor(editor, tab):
    def send(message, wp=0, lp=0):
        return gui.SendMessage(editor, message, wp, lp)

    # Replace the selection like a paste. WM_SETTEXT alone skips EN_CHANGE
    # on multiline edits and missed the old overflow-triggered scrollbar.
    text = "\r\n".join(f"192.0.2.{i}" for i in range(1, 81))
    send(win.EM_SETSEL, 0, -1)
    send(win.EM_REPLACESEL, 1, text)
    send(win.EM_SETSEL, 0, 0)
    send(win.EM_SCROLLCARET)
    left, top, right, bottom = gui.GetWindowRect(editor)
    assert not gui.GetWindowLong(editor, win.GWL_STYLE) & (win.WS_VSCROLL | win.WS_HSCROLL), (
        f"{tab} showed a scrollbar inside the IP field after paste")
    assert gui.GetClientRect(editor)[2] == right - left, f"{tab} reserved a scrollbar gutter"

    lines = wintypes.UINT()
    ctypes.windll.user32.SystemParametersInfoW(0x0068, 0, ctypes.byref(lines), 0)
    if lines.value:
        point = (((top + bottom) // 2 & 0xffff) << 16) | ((left + right) // 2 & 0xffff)
        for _ in range(2):
            send(win.WM_MOUSEWHEEL, (-60 & 0xffff) << 16, point)
        assert send(win.EM_GETFIRSTVISIBLELINE) > 0, f"{tab} ignored wheel input"
        send(win.WM_MOUSEWHEEL, 120 << 16, point)
        assert send(win.EM_GETFIRSTVISIBLELINE) == 0, f"{tab} could not scroll back to the top"

    send(win.EM_SETSEL, len(text), len(text))
    send(win.EM_SCROLLCARET)
    last = send(win.EM_POSFROMCHAR, len(text) - 1)
    assert last != -1 and 0 <= (last >> 16 & 0xffff) < bottom - top, f"{tab} hid the last IP"
    assert send(win.EM_GETLINECOUNT) == 80


def check_compact_sidebar(hwnd):
    dpi = ctypes.windll.user32.GetDpiForWindow(hwnd)
    widgets = []
    gui.EnumChildWindows(hwnd, lambda h, _: widgets.append(h), None)
    buttons = {gui.GetWindowText(h): h for h in widgets if gui.GetClassName(h) == "Button"}

    def fits(control):
        rect = gui.GetWindowRect(control)
        parent = gui.GetParent(control)
        while parent:
            left, top = gui.ClientToScreen(parent, (0, 0))
            _, _, width, height = gui.GetClientRect(parent)
            if not (left <= rect[0] < rect[2] <= left + width and top <= rect[1] < rect[3] <= top + height):
                return False
            parent = gui.GetParent(parent)
        return True

    for width, height in ((873, 711), (840, 530)):
        gui.SetWindowPos(hwnd, 0, 12, 12, round(width * dpi / 96), round(height * dpi / 96),
                         win.SWP_NOZORDER | win.SWP_NOACTIVATE)
        for tab, last in (("CDN", "立即检查并更新"), ("WARP", "验证候选入口")):
            gui.SendMessage(buttons[tab], win.BM_CLICK, 0, 0)
            wait_for(lambda: gui.IsWindowVisible(buttons[last]) and fits(buttons[last]),
                     f"{tab} bottom action was clipped at {width}x{height}")
            editor = next(h for h in widgets if gui.IsWindowVisible(h) and gui.GetClassName(h) == "Edit"
                          and gui.GetWindowLong(h, win.GWL_STYLE) & win.ES_MULTILINE)
            parent = gui.GetParent(editor)
            while parent and parent != hwnd:
                assert not gui.GetWindowLong(parent, win.GWL_STYLE) & (win.WS_VSCROLL | win.WS_HSCROLL), (
                    f"{tab} displayed an outer settings scrollbar")
                parent = gui.GetParent(parent)
            wait_for(lambda: fits(editor), f"{tab} input was clipped at {width}x{height}")
            check_status_indicator(hwnd)
            check_candidate_editor(editor, tab)

    # Measure the caret inside the app because its bundled font is private to
    # that process. A LOGFONT name alone would also pass after font substitution.
    gui.SendMessage(editor, win.WM_SETTEXT, 0, "iW.0汉字X")
    positions = [gui.SendMessage(editor, win.EM_POSFROMCHAR, i, 0) & 0xffff for i in range(7)]
    widths = [b - a for a, b in zip(positions, positions[1:])]
    assert widths[0] > 0 and len(set(widths[:4])) == 1 and widths[4] == widths[5]
    assert abs(widths[4] - 2 * widths[0]) <= 1, widths


def check_appearance(executable, size, monospace):
    with TemporaryDirectory() as data:
        profile = Path(data) / "WarpEndpoint"
        profile.mkdir()
        (profile / "appearance.json").write_text(json.dumps({"font_size_delta": size, "desktop_monospace": monospace}))
        with subprocess.Popen([executable],
                              env=dict(os.environ, LOCALAPPDATA=data)) as app:
            hwnd = None
            try:
                hwnd = wait_for(lambda: main_window(app.pid), "client did not open", timeout=20)
                if size == 0 and not monospace:
                    check_switches(hwnd)
                    check_title_bar(hwnd)
                    check_dropdown(hwnd)
                check_compact_sidebar(hwnd)
            finally:
                if hwnd:
                    gui.PostMessage(hwnd, win.WM_CLOSE, 0, 0)
                try:
                    app.wait(timeout=3)
                except subprocess.TimeoutExpired:
                    app.kill()


if __name__ == "__main__":
    ctypes.windll.user32.SetProcessDpiAwarenessContext(ctypes.c_void_p(-4))
    executable = str(Path(sys.argv[1]).resolve())
    for monospace in (False, True):
        for size in (0, -1, 1):
            check_appearance(executable, size, monospace)
    print("Module switching, caption, DPI, dropdowns, compact sidebar, fonts and status indicators passed")
