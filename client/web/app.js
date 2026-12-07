"use strict";
const byId = (id) => document.getElementById(id);
const value = (id) => byId(id).value;
let token =
  new URLSearchParams(location.hash.slice(1)).get("key") ||
  sessionStorage.getItem("access") ||
  "";
if (location.hash) history.replaceState(null, "", location.pathname);
let devices = [],
  warpRows = [],
  cdnRows = [],
  wBusy = false,
  cBusy = false,
  wAbort,
  cAbort,
  page = "warp";
let rankGroups = [[], []],
  resultView = "Results";
let hiddenCandidates = [];
let previousFamily = "both";
let checkedEndpoints = new Set();
const checkedCDN = new Set();
let cdnSource = "local", localCDN = [], dnsSnapshot = null;
let imported = null;
const protocolPorts = ["2408,500,1701,4500", "443,4443,8443,8095", "443"];
function tab(id) {
  page = id;
  for (const name of ["warp", "cdn"]) {
    byId(name).hidden = name !== id || !byId("login").hidden;
    byId(name + "Tab").setAttribute("aria-pressed", String(name === id));
  }
}
byId("warpTab").onclick = () => tab("warp");
byId("cdnTab").onclick = () => tab("cdn");
// Android 8 WebViews can abort an XMLHttpRequest even before Fetch supported cancellation.
class RequestGroup extends Set {
  abort() {
    this.aborted = true;
    this.forEach((request) => request.abort());
  }
}
function api(action, data = {}, group, raw = false) {
  return new Promise((resolve, reject) => {
    const req = new XMLHttpRequest();
    req.open("POST", "/api/" + action);
    req.setRequestHeader("Authorization", "Bearer " + token);
    req.setRequestHeader(
      "Content-Type",
      raw ? "text/plain" : "application/json",
    );
    req.onload = () => {
      if (req.status !== 200) {
        reject(Error(req.responseText.trim() || "请求失败"));
        return;
      }
      try {
        resolve(JSON.parse(req.responseText));
      } catch (err) {
        reject(err);
      }
    };
    req.onerror = () => reject(Error("工作区连接失败"));
    req.onabort = () => reject(new DOMException("已停止", "AbortError"));
    if (group) {
      if (group.aborted) {
        req.onabort();
        return;
      }
      group.add(req);
      req.onloadend = () => group.delete(req);
    }
    req.send(raw ? data : JSON.stringify(data));
  });
}
function dev() {
  return devices.find((d) => d.id === Number(value("device")));
}
function fileSelected() {
  return (
    value("proto") === "0" && value("device") === "file" && imported !== null
  );
}
function profileReady() {
  const device = dev();
  return fileSelected() || !!(device && device.ready);
}
function request() {
  const device = dev();
  const q = {
    protocol: Number(value("proto")),
    slot: device ? device.id : 0,
    revision: device ? device.revision : "",
    family: value("wf"),
    ports: value("ports"),
    candidates: value("wips"),
    speed: byId("speed").checked,
    rounds: Number(value("rounds")),
    timeout: Number(value("timeout")),
  };
  if (fileSelected()) Object.assign(q, imported.source);
  return q;
}
function cell(tr, text) {
  const td = tr.insertCell();
  td.textContent = text;
  return td;
}
function controls() {
  for (const id of [
    "proto",
    "device",
    "add",
    "ports",
    "wf",
    "wips",
    "speed",
    "library",
    "extra",
    "confFile",
    "forgetConfig",
    "rounds",
    "timeout",
  ])
    byId(id).disabled = wBusy;
  byId("importWG").hidden = value("proto") !== "0";
  byId("forgetConfig").hidden = !imported;
  byId("remove").disabled = wBusy || !dev();
  byId("register").disabled = wBusy || !dev() || dev().ready;
  for (const id of ["verify", "original", "verifyOriginal", "previewOriginal"])
    byId(id).disabled = wBusy || !profileReady();
  byId("export").disabled = byId("copyEndpoints").disabled =
    wBusy || !checkedEndpoints.size;
  const passed = warpRows.filter((r) => r.ok).length;
  byId("checkAll").disabled = wBusy || passed === 0;
  byId("checkAll").textContent =
    passed && checkedEndpoints.size === passed ? "清除勾选" : "全选通过";
  byId("append").disabled =
    wBusy ||
    resultView === "Results" ||
    !rankGroups[resultView === "4" ? 0 : 1].length;
  document
    .querySelectorAll("#wrows button")
    .forEach((b) => (b.disabled = wBusy));
  document
    .querySelectorAll("#rankRows input")
    .forEach((b) => (b.disabled = wBusy));
  document
    .querySelectorAll("#rankRows button")
    .forEach((b) => (b.disabled = wBusy || !profileReady()));
  document
    .querySelectorAll("#wrows input")
    .forEach((c) => (c.disabled = wBusy || c.dataset.passed !== "true"));
  byId("wstop").disabled = !wAbort;
  for (const id of ["cf", "cips", "count", "ctest", "infile", "service"])
    byId(id).disabled = cBusy;
  byId("cstop").disabled = !cAbort;
  byId("csv").disabled = byId("ccopy").disabled = !checkedCDN.size;
  byId("cAll").disabled = !cdnRows.length;
  byId("cAll").textContent = cdnRows.length && checkedCDN.size === cdnRows.length ? "清除勾选" : "全选";
  byId("cSelected").textContent = "已选 " + checkedCDN.size;
  document.querySelectorAll("[data-dns-step], #dnsSave").forEach(b => b.disabled = cBusy || !dnsSnapshot);
  document
    .querySelectorAll("#crows button")
    .forEach((b) => (b.disabled = cBusy));
}
function renderWarp() {
  const body = byId("wrows");
  body.textContent = "";
  hideYaml();
  const mode = value("wSort");
  const fastest = warpRows.reduce((n, r) => Math.max(n, r.mbps), 0);
  const lowest = warpRows.reduce(
    (n, r) => (r.latency > 0 ? Math.min(n, r.latency) : n),
    Infinity,
  );
  const score = (r) =>
    (fastest ? (0.6 * r.mbps) / fastest : 0) +
    (r.latency > 0 ? (0.4 * lowest) / r.latency : 0);
  const byLatency = (a, b) => (a.latency || Infinity) - (b.latency || Infinity);
  const byReliability = (a, b) => b.passes * a.attempts - a.passes * b.attempts;
  const rows = warpRows
    .slice()
    .sort(
      (a, b) =>
        Number(b.ok) - Number(a.ok) ||
        (mode === "speed"
          ? b.mbps - a.mbps
          : mode === "latency"
            ? byLatency(a, b)
            : mode === "reliability"
              ? byReliability(a, b)
              : Number(b.mbps > 0) - Number(a.mbps > 0) ||
                score(b) - score(a)) ||
        byReliability(a, b) ||
        byLatency(a, b),
    );
  for (const row of rows) {
    const tr = body.insertRow();
    const c = document.createElement("input");
    c.type = "checkbox";
    c.checked = checkedEndpoints.has(row.endpoint);
    c.dataset.passed = String(row.ok);
    c.value = row.endpoint;
    c.setAttribute("aria-label", "导出 " + row.endpoint);
    c.onchange = () => {
      if (c.checked) checkedEndpoints.add(row.endpoint);
      else checkedEndpoints.delete(row.endpoint);
      hideYaml();
      controls();
    };
    tr.insertCell().append(c);
    cell(tr, row.endpoint);
    cell(tr, row.ok && row.latency > 0 ? row.latency.toFixed(0) + " ms" : "—");
    cell(tr, row.mbps > 0 ? row.mbps.toFixed(2) : "—");
    cell(tr, row.passes + " / " + row.attempts);
    cell(tr, row.status);
    const b = document.createElement("button");
    b.textContent = "重测";
    b.onclick = () => verifyWarp(row.endpoint);
    tr.insertCell().append(b);
  }
  controls();
}
byId("wSort").onchange = renderWarp;
function candidateLines() {
  return value("wips")
    .split(/\r?\n/)
    .map((v) => v.trim())
    .filter(Boolean);
}
function matchesFamily(line, family) {
  return (
    family === "both" || (lineIP(line).includes(":") ? "6" : "4") === family
  );
}
byId("wf").onchange = () => {
  const next = value("wf");
  const all = Array.from(
    new Set(
      candidateLines().concat(
        hiddenCandidates.filter((s) => !matchesFamily(s, previousFamily)),
      ),
    ),
  );
  hiddenCandidates = all.filter((s) => !matchesFamily(s, next));
  byId("wips").value = all.filter((s) => matchesFamily(s, next)).join("\n");
  previousFamily = next;
  if (resultView !== "Results" && next !== "both") showView(next);
  else renderRanks();
  hideYaml();
};
function renderRanks() {
  if (resultView === "Results") return;
  const group = rankGroups[resultView === "4" ? 0 : 1],
    body = byId("rankRows"),
    selected = new Set(candidateLines().map(lineIP));
  body.textContent = "";
  const fragment = document.createDocumentFragment();
  for (const row of group) {
    const tr = document.createElement("tr"),
      cb = document.createElement("input");
    cb.type = "checkbox";
    cb.checked = selected.has(row.ip);
    cb.disabled = wBusy;
    cb.setAttribute("aria-label", "选入 " + row.ip);
    cb.onchange = () => {
      byId("wips").value = setRankCandidate(
        candidateLines(),
        row.ip,
        cb.checked,
      ).join("\n");
    };
    tr.insertCell().append(cb);
    cell(tr, row.ip);
    cell(tr, row.delay);
    const test = document.createElement("button");
    test.textContent = "单测";
    test.setAttribute("aria-label", "单测 " + row.ip);
    test.onclick = () => verifyWarp(row.ip, "ip");
    tr.insertCell().append(test);
    fragment.appendChild(tr);
  }
  body.appendChild(fragment);
  byId("rankSummary").textContent = group.length
    ? "收到 ICMP 回包 " +
      group.filter((r) => r.ok).length +
      " / " +
      group.length +
      " 个 IP。"
    : "点「测全库延迟」生成本榜。";
  controls();
}
function showView(id) {
  resultView = id;
  byId("ranks").hidden = id === "Results";
  byId("tunnels").hidden = id !== "Results";
  for (const name of ["Results", "4", "6"])
    byId("view" + name).setAttribute("aria-pressed", String(name === id));
  if (id !== "Results") renderRanks();
}
for (const id of ["Results", "4", "6"])
  byId("view" + id).onclick = () => showView(id);
byId("wips").onchange = renderRanks;
byId("append").onclick = () => {
  const n = Number(value("extra"));
  if (!Number.isInteger(n) || n < 1) {
    byId("ws").textContent = "请填写正整数。";
    return;
  }
  const lines = candidateLines(),
    selected = new Set(lines.map(lineIP)),
    group = rankGroups[resultView === "4" ? 0 : 1];
  const added = group
    .filter((row) => row.ok && !selected.has(row.ip))
    .slice(0, n)
    .map((row) => row.ip);
  byId("wips").value = lines.concat(added).join("\n");
  byId("ws").textContent =
    "已追加 " + added.length + " 个 IPv" + resultView + " 候选。";
  renderRanks();
};
function resetWarp() {
  warpRows = [];
  checkedEndpoints.clear();
  hiddenCandidates = [];
  previousFamily = value("wf");
  rankGroups = [[], []];
  byId("wips").value = "";
  showView("Results");
  renderWarp();
}
async function withProgress(work) {
  const group = (wAbort = new RequestGroup());
  controls();
  let finished = false,
    timer;
  async function poll() {
    try {
      const msg = await api("progress", {}, group);
      if (!finished && msg) byId("ws").textContent = msg;
    } catch (err) {
      /* The main request reports the outcome. */
    }
    if (!finished) timer = setTimeout(poll, 750);
  }
  timer = setTimeout(poll, 450);
  try {
    return await work(group);
  } finally {
    finished = true;
    clearTimeout(timer);
  }
}
byId("library").onclick = () =>
  warpAction(() =>
    withProgress(async (signal) => {
      const family = value("wf");
      showView(family === "6" ? "6" : "4");
      byId("ws").textContent = "正在测试所选地址族的 IP 库…";
      const data = await api("library", request(), signal);
      if (family !== "6") rankGroups[0] = data.groups[0];
      if (family !== "4") rankGroups[1] = data.groups[1];
      byId("wips").value = data.selected;
      renderRanks();
      byId("ws").textContent =
        "已按延迟选入各地址族前 10 个有响应的 IP，实际选入 " +
        new Set(candidateLines().map(lineIP)).size +
        " 个。";
    }),
  );
function verifyWarp(endpoint, mode = "endpoint") {
  return warpAction(() =>
    withProgress(async (signal) => {
      showView("Results");
      byId("ws").textContent = endpoint
        ? "正在重测 " + endpoint
        : "正在验证 WARP 隧道…";
      const q = request();
      if (!byId("timeout").checkValidity() || !value("timeout"))
        throw Error("单次超时应为 1 到 60 秒。");
      if (mode === "original") q.candidates = "";
      if (endpoint) {
        q.candidates = endpoint;
        q.family = "both";
      }
      const rows = await api(
        endpoint && mode === "endpoint" ? "retest" : "verify",
        q,
        signal,
      );
      if (endpoint) {
        const prior = new Map(warpRows.map((r) => [r.endpoint, r]));
        for (const row of rows) {
          const old = prior.get(row.endpoint);
          if (!row.ok) checkedEndpoints.delete(row.endpoint);
          else if (!old || !old.ok) checkedEndpoints.add(row.endpoint);
          prior.set(row.endpoint, row);
        }
        warpRows = Array.from(prior.values());
      } else {
        warpRows = rows;
        checkedEndpoints = new Set(
          rows.filter((r) => r.ok).map((r) => r.endpoint),
        );
      }
      renderWarp();
      byId("ws").textContent =
        "通过 " +
        warpRows.filter((v) => v.ok).length +
        " / " +
        warpRows.length +
        " 个入口。";
    }),
  );
}
function renderCDN() {
  const body = byId("crows");
  body.textContent = "";
  const present = new Set(cdnRows.map(r => r.ip));
  checkedCDN.forEach(ip => { if (!present.has(ip)) checkedCDN.delete(ip); });
  for (const row of cdnRows) {
    const tr = body.insertRow();
    const check = document.createElement("input");
    check.type = "checkbox";
    check.setAttribute("aria-label","选择 " + row.ip);
    check.checked = checkedCDN.has(row.ip);
    check.onchange = () => {
      if (check.checked) checkedCDN.add(row.ip);
      else checkedCDN.delete(row.ip);
      controls();
    };
    tr.insertCell().append(check);
    cell(tr, row.ip);
    cell(tr, row.latency_ms.toFixed(1) + " ms");
    cell(tr, row.bandwidth_mbps > 0 ? row.bandwidth_mbps.toFixed(2) : "—");
    cell(tr, row.colo || "—");
    const b = document.createElement("button");
    b.textContent = "重测";
    b.onclick = () => cdnSource === "local" ? cdnTest(row.ip) : dnsAction("retest", row.ip);
    tr.insertCell().append(b);
  }
  controls();
}
function showCDNSource(source) {
  cdnSource = source;
  cdnRows = source === "local" ? localCDN : (dnsSnapshot && dnsSnapshot[source]) || [];
  document.querySelectorAll("[data-source]").forEach(b => b.setAttribute("aria-pressed",String(b.dataset.source === source)));
  renderCDN();
}
byId("cAll").onclick = () => {
  const all = checkedCDN.size === cdnRows.length;
  checkedCDN.clear();
  if (!all) cdnRows.forEach(r => checkedCDN.add(r.ip));
  renderCDN();
};
document.querySelectorAll("[data-source]").forEach(b => b.onclick = () => showCDNSource(b.dataset.source));
async function refresh(preferred) {
  const list = await api("devices", { protocol: Number(value("proto")) });
  devices = list.items;
  byId("device").textContent = "";
  for (const d of devices) {
    byId("device").add(
      new Option(
        "设备 " +
          d.id +
          (d.ready ? " · 已就绪" : d.registered ? " · 待完成" : " · 未注册"),
        d.id,
      ),
    );
  }
  if (devices.length)
    byId("device").value = String(
      devices.some((d) => d.id === preferred) ? preferred : list.selected,
    );
  else byId("device").add(new Option("暂无设备", ""));
  if (imported && value("proto") === "0") {
    byId("device").add(new Option("配置 · " + imported.name, "file"));
    if (preferred === "file") byId("device").value = "file";
  }
  controls();
}
async function warpAction(work) {
  if (wBusy) return;
  wBusy = true;
  controls();
  try {
    await work();
  } catch (e) {
    byId("ws").textContent =
      e.name === "AbortError" ? "已停止验证。" : e.message;
  } finally {
    wAbort = null;
    wBusy = false;
    controls();
  }
}
byId("proto").onchange = () =>
  warpAction(async () => {
    byId("ports").value = protocolPorts[Number(value("proto"))];
    resetWarp();
    await refresh();
    byId("ws").textContent = "已切换协议。";
  });
byId("device").onchange = () =>
  warpAction(async () => {
    resetWarp();
    if (fileSelected()) {
      byId("ports").value = String(imported.port);
      byId("ws").textContent = "已切换到 " + imported.name + "。";
    } else {
      if (dev()) await api("select", request());
      byId("ports").value = protocolPorts[Number(value("proto"))];
      byId("ws").textContent = dev()
        ? "已切换设备。"
        : "请选择设备或导入 WireGuard 配置。";
    }
  });
byId("add").onclick = () =>
  warpAction(async () => {
    const n = await api("add", { protocol: Number(value("proto")) });
    resetWarp();
    byId("ports").value = protocolPorts[Number(value("proto"))];
    await refresh(n);
    byId("ws").textContent = "已新增设备 " + n + "，可手动注册。";
  });
byId("register").onclick = () =>
  warpAction(async () => {
    if (!confirm("接受 Cloudflare 应用服务条款并注册所选设备？")) return;
    const q = request();
    byId("ws").textContent = "正在注册设备…";
    try {
      await api("register", Object.assign(q, { accepted: true }));
      byId("ws").textContent = "设备已注册。";
    } finally {
      await refresh(q.slot);
    }
  });
byId("remove").onclick = () =>
  warpAction(async () => {
    const q = request();
    const msg = dev().registered
      ? "向 Cloudflare 注销设备 " +
        q.slot +
        " 并删除本机记录？使用这些凭据的节点将失去连接权限。"
      : "删除空设备 " + q.slot + "？";
    if (!confirm(msg)) return;
    try {
      await api("delete", q);
      resetWarp();
      byId("ws").textContent = "设备 " + q.slot + " 已删除。";
    } finally {
      await refresh(q.slot);
    }
  });
byId("original").onclick = () =>
  warpAction(async () => {
    byId("wips").value = await api("original", request());
    renderRanks();
    byId("ws").textContent = "已载入签发入口。";
  });
byId("verify").onclick = () => verifyWarp("");
byId("verifyOriginal").onclick = () => verifyWarp("", "original");
byId("wstop").onclick = () => {
  if (wAbort) wAbort.abort();
};
function saveText(name, text, type) {
  if (window.PlatformFiles) {
    window.PlatformFiles.save(name, text);
    return;
  }
  const url = URL.createObjectURL(new Blob([text], { type }));
  const a = document.createElement("a");
  a.href = url;
  a.download = name;
  a.click();
  setTimeout(() => URL.revokeObjectURL(url), 1500);
}
async function copy(text) {
  if (navigator.clipboard) {
    try {
      await navigator.clipboard.writeText(text);
      return;
    } catch (err) {
      /* Try selection-based clipboard access below. */
    }
  }
  const box = document.createElement("textarea");
  box.value = text;
  document.body.append(box);
  box.select();
  const ok = document.execCommand("copy");
  box.remove();
  if (!ok) throw Error("复制失败，可使用导出文件。");
}
function hideYaml() {
  byId("yamlPanel").hidden = true;
  byId("yaml").value = "";
}
function selectedEndpoints() {
  return Array.from(
    document.querySelectorAll("#wrows input:checked"),
    (c) => c.value,
  );
}
function nodeName() {
  const label = value("separator");
  return {
    fields: ["prefix", "name2", "name3", "name4"].map(value),
    separator: label === "空格" ? " " : label === "无连接符" ? "" : label,
  };
}
function showYaml(original) {
  return warpAction(async () => {
    const q = Object.assign(request(), { name: nodeName() });
    if (!original) {
      q.candidates = selectedEndpoints().join("\n");
      q.family = "both";
    }
    const yaml = await api(original ? "preview" : "export", q);
    showView("Results");
    byId("yaml").value = yaml;
    byId("yamlKind").textContent = original
      ? "原始节点 · 未验证"
      : "已验证节点 · " + checkedEndpoints.size + " 个";
    byId("yamlPanel").hidden = false;
    byId("ws").textContent = original
      ? "原始节点 YAML 已生成，可复制或保存。"
      : "已生成所选节点的 YAML。";
    if (original) byId("yamlPanel").scrollIntoView({ block: "nearest" });
    else saveText("warp-nodes.yaml", yaml, "text/yaml");
  });
}
byId("previewOriginal").onclick = () => showYaml(true);
byId("export").onclick = () => showYaml(false);
byId("wycopy").onclick = () => warpAction(() => copy(value("yaml")));
byId("wysave").onclick = () =>
  saveText("warp-nodes.yaml", value("yaml"), "text/yaml");
for (const id of ["prefix", "name2", "name3", "name4", "separator", "ports"])
  byId(id).addEventListener("input", hideYaml);
byId("checkAll").onclick = () => {
  const passed = warpRows.filter((r) => r.ok);
  checkedEndpoints = new Set(
    checkedEndpoints.size === passed.length
      ? []
      : passed.map((r) => r.endpoint),
  );
  renderWarp();
};
byId("copyEndpoints").onclick = () =>
  warpAction(async () => {
    await copy(selectedEndpoints().join("\n"));
    byId("ws").textContent =
      "已复制 " + checkedEndpoints.size + " 个入口的 IP 和端口。";
  });
async function cdnAction(work) {
  if (cBusy) return;
  cBusy = true;
  controls();
  try {
    await work();
  } catch (e) {
    byId("cs").textContent =
      e.name === "AbortError" ? "已停止，保留上次结果。" : e.message;
  } finally {
    cAbort = null;
    cBusy = false;
    controls();
  }
}
function cdnTest(ip) {
  return cdnAction(async () => {
    cAbort = new RequestGroup();
    controls();
    byId("cs").textContent = ip
      ? "正在重测 " + ip
      : "CFST 正在测试 TCP 延迟和下载速度…";
    const rows = await api(
      "cdn",
      {
        family: ip ? "both" : value("cf"),
        count: ip ? 1 : Number(value("count")),
        candidates: ip || value("cips"),
      },
      cAbort,
    );
    localCDN = ip
      ? [...localCDN.filter((r) => r.ip !== ip), ...rows].sort(
          (a, b) =>
            b.bandwidth_mbps - a.bandwidth_mbps || a.latency_ms - b.latency_ms,
        )
      : rows;
    showCDNSource("local");
    byId("cs").textContent = "本机测速完成，共 " + cdnRows.length + " 个结果。";
  });
}
byId("ctest").onclick = () => cdnTest("");
byId("cstop").onclick = () => {
  if (cAbort) cAbort.abort();
};
function readText(file) {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result);
    reader.onerror = () => reject(Error("无法读取所选文件"));
    reader.readAsText(file);
  });
}
byId("infile").onchange = () =>
  cdnAction(async () => {
    const f = byId("infile").files[0];
    if (!f) return;
    try {
      if (f.size > 8 * 1024 * 1024) throw Error("结果文件超过 8 MiB");
      localCDN = await api("cdn-import", await readText(f), undefined, true);
      showCDNSource("local");
      byId("cs").textContent = "已导入 " + cdnRows.length + " 条结果。";
    } finally {
      byId("infile").value = "";
    }
  });
byId("service").onclick = () =>
  cdnAction(async () => {
    localCDN = await api("cdn-service");
    showCDNSource("local");
    byId("cs").textContent = "已读取测速服务的 " + cdnRows.length + " 条结果。";
  });
byId("csv").onclick = () => {
  const escape = (s) => '"' + String(s).replace(/"/g, '""') + '"';
  const lines = cdnRows.filter(r => checkedCDN.has(r.ip)).map((r) =>
    [r.ip, r.latency_ms, r.bandwidth_mbps, r.colo].map(escape).join(","),
  );
  saveText(
    "cdn-ranking.csv",
    "\ufeffIP 地址,平均延迟(ms),下载速度(Mbps),地区码\r\n" + lines.join("\r\n"),
    "text/csv",
  );
};
byId("ccopy").onclick = () =>
  cdnAction(async () => {
    await copy(cdnRows.filter(r => checkedCDN.has(r.ip)).map(r => r.ip).join("\n"));
    byId("cs").textContent = "已复制 " + checkedCDN.size + " 个 IP。";
  });

const dnsFields = { domain:"dnsDomain", zone:"dnsZone", type:"dnsType", count:"dnsCount", interval:"dnsInterval",
  jitterMin:"dnsMin", jitterMax:"dnsMax", maxLatency:"dnsLatency", minSpeed:"dnsSpeed", keep:"dnsKeep" };
function localTime(stamp) { return stamp && !stamp.startsWith("0001") ? new Date(stamp).toLocaleString() : "—"; }
function displayDNS(v, fill) {
  dnsSnapshot = v;
  if (fill) {
    Object.keys(dnsFields).forEach(k => byId(dnsFields[k]).value = v.config[k]);
    byId("dnsEnabled").checked = v.config.enabled;
    byId("dnsToken").value = "";
    byId("dnsToken").placeholder = v.hasToken ? "已配置，留空沿用" : "Cloudflare API Token";
  }
  byId("dnsStatus").textContent = [v.message, v.config.enabled ? "下次检查 " + localTime(v.next) : "定时更新已关闭"].filter(Boolean).join(" · ");
  const history = (v.history || []).map(h => localTime(h.time) + "\n" + (h.before || []).join(", ") + " → " + h.after.join(", "));
  byId("dnsRecords").textContent = (v.current || []).join("\n") + (history.length ? "\n\n" + history.join("\n\n") : "") || "尚无记录";
  byId("dnsResults").hidden = !["ranked","checked","fresh"].some(k => v[k] && v[k].length);
  if (cdnSource !== "local") showCDNSource(cdnSource);
  controls();
}
let dnsRefreshActive = false;
async function refreshDNS(fill) {
  if (dnsRefreshActive) return;
  dnsRefreshActive = true;
  try {
    const v = await api("dns-status", {revision: !fill && dnsSnapshot ? dnsSnapshot.revision || "" : ""});
    if (!v.unchanged) displayDNS(v,fill);
  }
  catch(e) { byId("dnsStatus").textContent=e.message; }
  finally { dnsRefreshActive=false; }
}
byId("dnsPanel").ontoggle = () => { if (byId("dnsPanel").open && !dnsSnapshot) refreshDNS(true); };
function dnsAction(step, ip) {
  return cdnAction(async () => {
    const body = {};
    if(step === "save") {
      body.dns = { token:value("dnsToken"), enabled:byId("dnsEnabled").checked };
      Object.keys(dnsFields).forEach(k => {
        const el = byId(dnsFields[k]);
        if (el.type === "number" && (!el.value.trim() || !el.checkValidity())) throw Error("请检查 " + el.parentElement.textContent.trim());
        body.dns[k] = el.type === "number" ? Number(el.value) : el.value;
      });
    }
    if(ip) body.candidates=ip;
    cAbort = new RequestGroup();
    controls();
    byId("cs").textContent="正在处理 Cloudflare DNS…";
    try {
      const v=await api("dns-"+step,body,cAbort);
      displayDNS(v,step==="save");
      const source = {check:"checked",discover:"fresh",rank:"ranked",run:"ranked",write:"ranked"}[step];
      if (source && v[source]) showCDNSource(source);
      byId("cs").textContent = step==="save" ? "已保存 DNS 设置。" : v.message;
    } catch(err) {
      await refreshDNS(false);
      throw err;
    }
  });
}
byId("dnsSave").onclick=()=>dnsAction("save");
document.querySelectorAll("[data-dns-step]").forEach(b => b.onclick=()=>dnsAction(b.dataset.dnsStep));
setInterval(()=>{if(page==="cdn" && !document.hidden && !cBusy && dnsSnapshot && (byId("dnsPanel").open || dnsSnapshot.config.enabled)) refreshDNS(false);},15000);
async function useConfig(name, source) {
  const port = await api(
    "check-config",
    Object.assign({ protocol: 0, slot: 0 }, source),
  );
  if (imported) await api("forget-config", imported.source);
  imported = { name, source, port };
  resetWarp();
  await refresh("file");
  byId("ports").value = String(port);
  byId("ws").textContent = "已载入 " + name + "，可直接验证入口或预览节点。";
}
byId("confFile").onchange = () =>
  warpAction(async () => {
    const file = byId("confFile").files[0];
    if (!file) return;
    try {
      if (file.size > 1024 * 1024) throw Error("WireGuard 配置超过 1 MiB");
      await useConfig(file.name, { config: await readText(file) });
    } finally {
      byId("confFile").value = "";
    }
  });
byId("forgetConfig").onclick = () =>
  warpAction(async () => {
    const wasActive = fileSelected();
    const selected = dev();
    await api("forget-config", imported.source);
    imported = null;
    if (wasActive) {
      resetWarp();
      byId("ports").value = protocolPorts[0];
    }
    await refresh(selected && selected.id);
    byId("ws").textContent = "已移除导入的配置。";
  });
function appearanceFields() {
  return {
    font_family: value("fontFamily").trim(),
    font_size_delta: Number(value("fontSize")),
    neu: {
      tone: Number(value("tone")),
      depth: Number(value("depth")),
      radius: Number(value("radius")),
      accent_hex: value("accent"),
    },
  };
}
function drawAppearance(cfg) {
  const root = document.documentElement;
  root.dataset.tone = String(cfg.neu.tone);
  root.dataset.depth = String(cfg.neu.depth);
  root.style.setProperty("--radius", [14, 20, 26][cfg.neu.radius] + "px");
  root.style.setProperty("--size", 15 + cfg.font_size_delta + "px");
  root.style.setProperty(
    "--ui-font",
    JSON.stringify(cfg.font_family || "Segoe UI"),
  );
  const color = cfg.neu.accent_hex || "#6353bd";
  root.style.setProperty("--accent", color);
  const rgb = [1, 3, 5].map((i) => parseInt(color.slice(i, i + 2), 16) / 255);
  const light = rgb.map((v) =>
    v <= 0.04045 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4),
  );
  root.style.setProperty(
    "--on-accent",
    light[0] * 0.2126 + light[1] * 0.7152 + light[2] * 0.0722 > 0.18
      ? "#101522"
      : "#fff",
  );
}
function loadAppearance(cfg) {
  for (const id of ["tone", "depth", "radius"])
    byId(id).value = String(cfg.neu[id]);
  byId("accent").value = cfg.neu.accent_hex || "#6353bd";
  byId("fontFamily").value = cfg.font_family;
  byId("fontSize").value = String(cfg.font_size_delta);
  drawAppearance(cfg);
}
byId("appearanceToggle").onclick = () => {
  const box = byId("appearance");
  box.hidden = !box.hidden;
  byId("appearanceToggle").setAttribute("aria-expanded", String(!box.hidden));
  if (!box.hidden) box.scrollIntoView({ block: "nearest" });
};
byId("appearance").oninput = () => {
  drawAppearance(appearanceFields());
  byId("appearanceStatus").textContent = "";
};
byId("saveAppearance").onclick = async () => {
  const button = byId("saveAppearance");
  button.disabled = true;
  try {
    await api("appearance", { appearance: appearanceFields() });
    byId("appearanceStatus").textContent = "外观已保存。";
  } catch (e) {
    byId("appearanceStatus").textContent = e.message;
  } finally {
    button.disabled = false;
  }
};
async function init() {
  try {
    const info = await api("info");
    sessionStorage.setItem("access", token);
    byId("login").hidden = true;
    byId("appearanceToggle").hidden = false;
    loadAppearance(info.appearance);
    byId("service").hidden = !info.remote;
    ["prefix", "name2", "name3", "name4"].forEach(
      (id, i) => (byId(id).value = info.name.fields[i]),
    );
    byId("separator").value =
      info.name.separator === " "
        ? "空格"
        : info.name.separator === ""
          ? "无连接符"
          : info.name.separator;
    tab(page);
    await refreshDNS(true);
    await warpAction(async () => {
      if (info.launchName) await useConfig(info.launchName, { launch: true });
      else await refresh();
      if (info.openError) byId("ws").textContent = info.openError;
    });
  } catch (e) {
    byId("login").hidden = false;
    tab(page);
    byId("loginStatus").textContent = e.message;
  }
}
byId("enter").onclick = () => {
  token = value("token");
  init();
};
init();
