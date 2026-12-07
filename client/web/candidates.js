"use strict";
function lineIP(line) {
  if (line[0] === "[") line = line.slice(1, line.indexOf("]"));
  if (/^[\d.]+:\d+$/.test(line)) return line.slice(0, line.lastIndexOf(":"));
  if (line.includes(":")) {
    try {
      const canonical = new URL("http://[" + line + "]/").hostname.slice(1, -1);
      const mapped = /^::ffff:([0-9a-f]+):([0-9a-f]+)$/.exec(canonical);
      if (!mapped) return canonical;
      const a = parseInt(mapped[1], 16),
        b = parseInt(mapped[2], 16);
      return [a >> 8, a & 255, b >> 8, b & 255].join(".");
    } catch (err) {
      /* The API reports invalid candidate lines when tested. */
    }
  }
  return line;
}
function setRankCandidate(lines, ip, enabled) {
  const target = lineIP(ip);
  if (!enabled) return lines.filter((line) => lineIP(line) !== target);
  return lines.some((line) => lineIP(line) === target)
    ? lines
    : lines.concat(target);
}

if (typeof module !== "undefined")
  module.exports = { lineIP, setRankCandidate };
