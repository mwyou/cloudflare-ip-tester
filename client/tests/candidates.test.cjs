const { deepEqual } = require("node:assert/strict");
const { test } = require("node:test");
const { setRankCandidate } = require("../web/candidates.js");

test("手选排行榜只更改当前 IP，保留其他地址族及自定义端口", () => {
  const custom = "192.0.2.2:4500";
  const v6 = "[2001:0db8:0:0:0:0:0:2]:443";
  let selected = [custom, "192.0.2.1", v6];
  selected = setRankCandidate(selected, "192.0.2.1", false);
  selected = setRankCandidate(selected, "192.0.2.2", true);
  selected = setRankCandidate(selected, "2001:db8::2", true);
  selected = setRankCandidate(selected, "192.0.2.3", true);
  deepEqual(selected, [custom, v6, "192.0.2.3"]);
  deepEqual(setRankCandidate(selected, "2001:db8::2", false), [
    custom,
    "192.0.2.3",
  ]);
});
