const $ = (id) => document.getElementById(id);
const esc = (v) =>
  String(v ?? "").replace(/[<>&"']/g, (c) => "&#" + c.charCodeAt(0) + ";");
const fmt = (n) => Math.round(n).toLocaleString();
const pct = (n) => (100 * n).toFixed(2) + "%";
const params = (p) =>
  Object.entries(p)
    .map(([k, v]) => esc(k) + " = " + esc(v))
    .join(" · ");
const cost = (e) =>
  e.estimated_max_usd == null
    ? "Unpriced"
    : "$" + e.estimated_max_usd.toFixed(3);
const date = (t) =>
  new Date(t).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "numeric",
    minute: "2-digit",
  });
let historyRows = [],
  current = "",
  catalog = [],
  approved,
  timer,
  selected,
  runTimer,
  generation = 0;
async function api(path, method = "GET", input) {
  const res = await fetch("/v1/" + path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  const data = await res.json();
  $("connection").textContent = "API online";
  $("connection").className = "online";
  if (!res.ok) throw Error(data.error || res.statusText);
  return data;
}
function action(fn) {
  return async (e) => {
    const message = $("editor").open ? $("issue") : $("error");
    message.textContent = "";
    try {
      await fn(e);
    } catch (err) {
      message.textContent = err.message;
      if (err instanceof TypeError && err.message.includes("fetch")) {
        $("connection").textContent = "Disconnected";
        $("connection").className = "";
      }
    }
  };
}
function sidebar() {
  const q = $("search").value.toLowerCase();
  $("history").innerHTML =
    historyRows
      .filter((r) => r.name.toLowerCase().includes(q))
      .map(
        (r) =>
          `<button data-id="${r.id}" class="${current === r.id ? "active" : ""}" aria-current="${current === r.id}"><span class="planet" style="--hue:${parseInt(r.id.slice(0, 2), 16) * 2}deg"></span><span><span class="historyName">${esc(r.name)}</span><small>${date(r.submitted_at)}</small><small class="status"> ${r.running + r.queued ? "Active" : r.failed ? "Failed" : r.cancelled ? "Cancelled" : "Complete"}</small></span></button>`,
      )
      .join("") || "<small>No matching experiments</small>";
}
async function load(id = current) {
  const token = ++generation;
  clearTimeout(timer);
  const list = await api("sweeps?limit=50");
  if (token !== generation) return;
  historyRows = list.sweeps;
  if (id !== current) tab = "overview";
  current = id || historyRows[0]?.id;
  sidebar();
  if (!current) {
    $("content").innerHTML =
      `<div class="empty"><span class="eyebrow">Local CPU lab</span><h1>Which features fit a circle?</h1><p>Train a small classifier on a noisy disk. Compare linear, quadratic and Fourier features across four seeds, then test the winner on fresh data. No GPU required.</p><button class="primary" id="start">Explore the first experiment →</button></div>`;
    $("start").onclick = () => edit();
    return;
  }
  const data = await api("sweeps/" + current + "/report");
  if (token !== generation) return;
  snapshot = data;
  render(data);
  if (
    !data.report.complete ||
    historyRows.some(
      (r) => r.id === data.validation_sweep_id && (r.running || r.queued),
    )
  )
    timer = setTimeout(
      action(() => load()),
      1600,
    );
}
// Plot only matched observations. The primary table still shows incomplete groups.
function pairedChart(report, runs) {
  if (report.best_index <= 0) return "";
  const groups = report.groups;
  const matches = (row, index) =>
    Object.entries(groups[index].parameters).every(
      ([k, v]) => row.parameters[k] === v,
    );
  const leader = runs.filter(
    (row) => row.metrics && matches(row, report.best_index),
  );
  const baseline = new Map(
    runs
      .filter((row) => row.metrics && matches(row, 0))
      .map((row) => [row.seed, row.metrics.validation_accuracy]),
  );
  const pairs = leader.filter((row) => baseline.has(row.seed));
  if (!pairs.length) return "";
  return `<div class="card"><div class="row"><h2>${icon("pulse")}Accuracy by seed</h2>
 <small><span class="dot base"></span> Baseline &nbsp; <span class="dot winner"></span> Leader</small></div>
 <div class="pairs">${pairs
   .map((row) => {
     const a = baseline.get(row.seed) * 100,
       b = row.metrics.validation_accuracy * 100;
     return `<div class="pair"><span>Seed ${row.seed}</span><span class="baseValue">${a.toFixed(1)}%</span>
 <div class="scale"><div class="span" style="left:${Math.min(a, b)}%;width:${Math.abs(b - a)}%"></div>
 <span class="dot base" style="left:${a}%"></span><span class="dot winner" style="left:${b}%"></span></div>
 <span class="leadValue">${b.toFixed(1)}%</span></div>`;
   })
   .join(
     "",
   )}</div><small>Each line connects matched runs on a 0–100% scale.</small></div>`;
}
// Each theme supplies its own surfaces and data colours. The space artwork
// is shared, with the hue applied only to its decorative layer.
const palettes = [
  {
    name: "Nebula",
    bg: "#080911",
    panel: "#12121f",
    accent: "#b9a1ff",
    mint: "#69e7c6",
    button: "#8057ea",
    hue: "0deg",
  },
  {
    name: "Deep Space",
    bg: "#040c18",
    panel: "#0e1d33",
    accent: "#70cfff",
    mint: "#ffc57c",
    button: "#237ecd",
    hue: "-45deg",
  },
  {
    name: "Aurora",
    bg: "#051210",
    panel: "#0b2421",
    accent: "#61ecd0",
    mint: "#c7ed7b",
    button: "#168570",
    hue: "-103deg",
  },
  {
    name: "Solar Flare",
    bg: "#120c0a",
    panel: "#281a16",
    accent: "#ffae70",
    mint: "#ff84b4",
    button: "#bd5029",
    hue: "142deg",
  },
  {
    name: "Redshift",
    bg: "#120814",
    panel: "#241327",
    accent: "#ff8ec8",
    mint: "#83caff",
    button: "#c04386",
    hue: "72deg",
  },
];
function applyPalette(element, palette) {
  for (const [key, value] of Object.entries(palette))
    if (key !== "name") element.style.setProperty("--" + key, value);
}
function theme(name) {
  const palette = palettes.find((p) => p.name === name) || palettes[0];
  applyPalette(document.documentElement, palette);
  $("themeName").textContent = palette.name;
  $("themeButton").title = "Colour scheme · " + palette.name;
  for (const button of $("palettes").children)
    button.setAttribute(
      "aria-pressed",
      String(button.dataset.name === palette.name),
    );
}
for (const palette of palettes) {
  const option = document.createElement("button");
  option.dataset.name = palette.name;
  applyPalette(option, palette);
  option.innerHTML =
    '<span class="miniature"></span>' +
    palette.name +
    '<span class="samples"><i></i><i></i><i></i></span>';
  option.onclick = () => {
    theme(palette.name);
    localStorage.setItem("worldsweep.theme", palette.name);
    $("paletteMenu").hidePopover();
  };
  $("palettes").append(option);
}
theme(localStorage.getItem("worldsweep.theme"));

const icons = ["Parallax", "Branches", "Superposition", "Horizon"];
function choose(name) {
  if (!icons.includes(name)) name = icons[0];
  const path = "/icons/" + name.toLowerCase() + ".svg";
  $("symbol").src = path;
  $("favicon").href = path;
  $("options").innerHTML = icons
    .map(
      (i) =>
        `<button data-icon="${i}" aria-pressed="${name === i}"><img src="/icons/${i.toLowerCase()}.svg" alt="">${i}</button>`,
    )
    .join("");
}
choose(localStorage.getItem("worldsweep.icon"));
$("brand").onclick = () => $("identity").showModal();
$("changeIcon").onclick = () => {
  $("paletteMenu").hidePopover();
  $("identity").showModal();
};
$("options").onclick = (e) => {
  const name = e.target.closest("button")?.dataset.icon;
  if (name) {
    choose(name);
    localStorage.setItem("worldsweep.icon", name);
    $("identity").close();
  }
};
function icon(name) {
  const shapes = {
    fork: '<circle cx="6" cy="5" r="2"/><circle cx="18" cy="6" r="2"/><circle cx="6" cy="19" r="2"/><path d="M6 7v10m0-2c0-5 12-1 12-7"/>',
    export: '<path d="M12 3v12m-5-5 5 5 5-5M4 15v5h16v-5"/>',
    cpu: '<rect x="5" y="5" width="14" height="14" rx="3"/><path d="M9 2v3m6-3v3M9 19v3m6-3v3M2 9h3m-3 6h3m14-6h3m-3 6h3M9 9h6v6H9z"/>',
    check: '<circle cx="12" cy="12" r="9"/><path d="m8 12 3 3 5-6"/>',
    stack: '<path d="m12 3 10 5-10 5L2 8zM2 12l10 5 10-5M2 16l10 5 10-5"/>',
    pulse: '<path d="M2 12h5l3-8 4 16 3-8h5"/>',
    grid: '<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/>',
    chart: '<path d="M4 20V10m7 10V4m7 16v-7"/>',
    target:
      '<circle cx="12" cy="12" r="9"/><circle cx="12" cy="12" r="5"/><circle cx="12" cy="12" r="1"/>',
    arrow: '<path d="M3 12h17m-7-7 7 7-7 7"/>',
  };
  return `<svg aria-hidden="true" width="17" height="17" viewBox="0 0 24 24" stroke="currentColor" fill="none" stroke-linecap="round" stroke-linejoin="round" stroke-width="1.7">${shapes[name]}</svg>`;
}
let tab = "overview",
  snapshot;
const label = (v) => esc(v.replaceAll("_", " "));
const shortParams = (p) =>
  Object.entries(p)
    .map(
      ([k, v]) =>
        `<span title="${label(k)}">${k === "features" || k === "precision" ? "" : label(k) + " "}${esc(v)}</span>`,
    )
    .join(" <em>·</em> ");
function comparison(groups, leader) {
  return `<section class="card compare"><div class="row"><h2>${icon("chart")}Configuration accuracy</h2><small>${groups.length} tested</small></div>
 <div class="bars">${groups
   .map(
     (
       g,
       i,
     ) => `<div class="barRow ${leader === i ? "best" : i === 0 ? "baseline" : ""}">
 <div class="row"><div>${shortParams(g.parameters)} ${i === 0 ? '<span class="badge">Baseline</span>' : ""}${leader === i ? '<span class="badge">Leader</span>' : ""}</div><b>${g.n ? pct(g.accuracy) : "—"}</b></div>
 <div class="meter"><i style="width:${100 * g.accuracy}%"></i></div></div>`,
   )
   .join("")}</div>
 </section>`;
}
function timeline(runs) {
  const total = runs.length;
  return `<section class="card"><div class="row"><h2>${icon("pulse")}Run status</h2><small>${total} runs</small></div><div class="bars">${[
    "succeeded",
    "running",
    "queued",
    "failed",
    "cancelled",
    "pruned",
  ]
    .map((status) => {
      const count = runs.filter((x) => x.status === status).length;
      return count
        ? `<div class="barRow"><div class="row"><span>${status}</span><b>${count}</b></div><div class="meter"><i style="width:${(count / total) * 100}%"></i></div></div>`
        : "";
    })
    .join("")}</div></section>`;
}
function reportHeader(spec, r, runs, validation) {
  const best = r.groups[r.best_index],
    done = runs.filter((x) => !["running", "queued"].includes(x.status)).length;
  const retry = runs.some((x) => ["failed", "cancelled"].includes(x.status));
  const status = !r.complete
    ? "In progress"
    : runs.every((x) => x.status === "cancelled")
      ? "Cancelled"
      : retry
        ? "Partial results"
        : "Complete";
  const isSpeed = spec.objective === "throughput";
  const gain =
    best &&
    (isSpeed ? best.paired_speed_delta : 100 * best.paired_accuracy_delta);
  const title = spec.name.replace(/^Validation · /, "");
  const meta =
    spec.name !== title
      ? "Validation"
      : spec.parent_sweep_id
        ? "Follow-up"
        : "Experiment";
  const metric = best
    ? isSpeed
      ? fmt(best.speed)
      : pct(best.accuracy)
    : `${done}/${runs.length}`;
  const next = validation
    ? `<button class="follow" data-id="${validation}">View validation ${icon("arrow")}</button>`
    : best
      ? `<button class="follow" data-mode="validate">Validate on fresh seeds ${icon("arrow")}</button>`
      : "";
  return `<div class="row heading"><div class="crumb">${icon("stack")} <span>${meta}</span> <em>/</em> <span class="mono">${current.slice(0, 8)}</span> <span class="state ${status === "Complete" ? "ok" : ""}">${status}</span></div>
 <div class="actions"><button data-mode="fork">${icon("fork")}Fork plan</button><a class="button" href="/v1/sweeps/${current}/report" download="report.json">${icon("export")}Export JSON</a></div></div>
 <h1>${esc(title)}</h1>
 <div class="meta">${icon("cpu")}${spec.gpus_per_run ? "GPU" : "CPU"}<em>·</em>${esc(spec.workload)}<em>·</em>${esc(spec.strategy || "grid")}<em>·</em>${pct(spec.min_accuracy || 0)} floor ${spec.parent_sweep_id ? `<button class="link" data-id="${esc(spec.parent_sweep_id)}">${icon("fork")}Parent sweep ↗</button>` : ""}</div>
 <section class="hero"><div class="cosmos"><div class="eyebrow">${icon("target")}${best ? (isSpeed ? "Best throughput · samples/s" : "Best accuracy") : "Runs resolved"}</div>
 <div class="score"><strong>${metric}</strong>${best && r.best_index > 0 ? `<span class="delta ${gain < 0 ? "minus" : ""}">${gain >= 0 ? "↗ +" : "↘ "}${gain.toFixed(2)} ${isSpeed ? "samples/s" : "pp"}</span><span class="versus">vs baseline</span>` : ""}</div>
 <div class="config">${best ? shortParams(best.parameters) + ` <em>·</em> ${best.pairs} paired seed${best.pairs === 1 ? "" : "s"}` : esc(r.recommendation)}</div>
 <div class="actions">${next}${retry ? '<button data-mode="retry">Review retries</button>' : ""}${!r.complete ? '<button class="danger" id="cancel">Cancel sweep</button>' : ""}</div></div>
 <div class="stats">${[
   ["stack", "Resolved", done + " / " + runs.length],
   ["check", "Succeeded", runs.filter((x) => x.status === "succeeded").length],
   ["fork", "Pruned", runs.filter((x) => x.status === "pruned").length],
   ["cpu", "GPU estimate", cost(r.estimate)],
 ]
   .map(([i, k, v]) => `<div>${icon(i)}<small>${k}</small><b>${v}</b></div>`)
   .join("")}</div></section>
 <div class="tabs">${["overview", "runs", "plan"].map((k) => `<button data-tab="${k}" aria-pressed="${tab === k}">${k}${k === "runs" ? ` <span>${runs.length}</span>` : ""}</button>`).join("")}</div>`;
}

function render({ runs, spec, report: r, validation_sweep_id }) {
  const head = reportHeader(spec, r, runs, validation_sweep_id);
  if (tab === "plan") {
    $("content").innerHTML =
      head +
      `<section class="card"><div class="row"><h2>${icon("grid")}Approved specification</h2><small>Up to ${r.estimate.max_compute_seconds}s of compute</small></div><pre>${esc(JSON.stringify(spec, null, 2))}</pre></section>`;
    return;
  }
  const groupRows = r.groups
    .map(
      (
        g,
        i,
      ) => `<tr class="${i === r.best_index ? "best" : ""}"><td>${params(g.parameters)} ${!i ? '<span class="badge">Baseline</span>' : ""} ${i === r.best_index ? '<span class="badge">Leader</span>' : ""}</td>
 <td>${g.pairs}/${spec.seeds.length}</td>
 <td>${g.n ? pct(g.accuracy) : "—"}<div class="meter"><i style="width:${g.accuracy * 100}%"></i></div></td>
 <td>${g.pairs ? (g.paired_accuracy_delta * 100).toFixed(2) : "—"}</td><td>${g.paired_delta_sd == null ? "—" : (100 * g.paired_delta_sd).toFixed(2)}</td>
 <td>${g.n ? fmt(g.speed) : "—"}</td><td>${g.pareto ? "◆" : "–"}</td></tr>`,
    )
    .join("");
  const overview = `<div class="plots">${comparison(r.groups, r.best_index)}${pairedChart(r, runs) || timeline(runs)}</div>
 <div class="card"><div class="row"><h2>${icon("grid")}Configuration comparison</h2><small>◆ Accuracy / speed frontier</small></div>
 <div class="scroll"><table><thead><tr><th>Configuration</th><th>Pairs</th><th>Accuracy</th><th>Δ pp</th><th>SD pp</th><th>Samples/s</th><th>◆</th></tr></thead><tbody>${groupRows}</tbody></table></div>
 <small>Δ and sample SD use matched seeds against the baseline, in percentage points. Only fully paired configurations qualify.</small></div>
 `;
  const ledger = `
 <div class="card"><h2>${icon("stack")}Run ledger</h2><small>${r.timed_runs ? Number(r.training_seconds).toFixed(3) + "s measured training over " + r.timed_runs + " runs" : ""}${r.training_cost_usd != null ? " · $" + Number(r.training_cost_usd).toFixed(4) + " training only" : ""}</small><div class="scroll"><table><thead><tr><th>Configuration</th><th>Seed</th><th>Status</th><th>Accuracy</th><th>Queue</th><th>Elapsed</th><th>Run</th></tr></thead><tbody>
 ${runs.map((x) => `<tr><td>${params(x.parameters)}</td><td>${x.seed}</td><td><span class="badge ${esc(x.status)}">${esc(x.cancel_requested && x.status === "running" ? "stopping" : x.cluster?.phase || x.status)}</span></td><td>${x.metrics ? pct(x.metrics.validation_accuracy) : "—"}</td><td>${x.started_at ? ((new Date(x.started_at) - new Date(x.created_at)) / 1000).toFixed(2) + "s" : "—"}</td><td>${x.started_at ? ((new Date(x.finished_at || Date.now()) - new Date(x.started_at)) / 1000).toFixed(2) + "s" : "—"}</td><td><button class="link" data-run="${x.id}">${x.id.slice(0, 7)} ↗</button></td></tr>`).join("")}</tbody></table></div></div>
 <p class="note">GPU estimates use planned timeouts and the supplied rate. Elapsed time includes dispatch and admission.</p>`;
  $("content").innerHTML = head + (tab === "overview" ? overview : "") + ledger;
}
function template() {
  const w = catalog[$("templates").selectedIndex];
  const cpu = !w.gpus;
  const spec = {
    name: cpu ? "Which features fit a circle?" : w.name,
    workload: w.name,
    seeds: cpu ? [7, 19, 42, 61] : [7],
    grid: cpu
      ? { features: w.grid.features, learning_rate: ["0.05", "0.2"] }
      : Object.fromEntries(
          Object.entries(w.grid).map(([k, v]) => [
            k,
            v.slice(0, w.name === "cifar10-cnn-smoke-v1" ? 2 : 1),
          ]),
        ),
    gpus_per_run: w.gpus,
    timeout_seconds: cpu ? 3 : w.max_timeout_seconds,
    objective: "accuracy",
    min_accuracy: cpu ? 0.9 : 0,
    strategy: cpu ? "adaptive" : "grid",
    validation_seeds: cpu ? [101, 102, 103, 104] : undefined,
    max_compute_seconds: cpu ? 96 : w.max_timeout_seconds * w.max_runs,
  };
  $("spec").value = JSON.stringify(spec, null, 2);
}
function edit(spec) {
  $("issue").textContent = "";
  $("title").textContent = spec ? "Follow-up experiment" : "New experiment";
  $("edit").hidden = false;
  $("review").hidden = true;
  $("templates").value = spec?.workload || "classifier-cpu-v1";
  if (spec) $("spec").value = JSON.stringify(spec, null, 2);
  else template();
  $("editor").showModal();
}
$("preview").onclick = action(async () => {
  const p = await api(
    "experiments/preview",
    "POST",
    JSON.parse($("spec").value),
  );
  approved = { id: crypto.randomUUID(), spec: p.spec };
  $("plan").innerHTML =
    `<h2>${esc(p.spec.name)}</h2><p>${p.run_count} runs${p.estimate.max_validation_runs ? " + up to " + p.estimate.max_validation_runs + " automatic validation runs (leader vs baseline)" : ""} · ≤ ${p.estimate.max_compute_seconds}s total compute · ${p.estimate.gpu_seconds}s GPU · ${cost(p.estimate)} estimated GPU maximum</p>
 <p>${p.spec.gpus_per_run ? "Requires a matching GPU worker." : "Uses the built-in CPU worker when started with -cpu."}</p>
 <pre>${esc(JSON.stringify(p, null, 2))}</pre>`;
  $("review").hidden = false;
  $("edit").hidden = true;
});
$("submit").onclick = action(async () => {
  $("submit").disabled = true;
  try {
    const out = await api("sweeps/" + approved.id, "PUT", approved.spec);
    $("editor").close();
    if (location.hash === "#/compute") location.hash = "#/experiments";
    await load(out.id);
  } finally {
    $("submit").disabled = false;
  }
});
async function details(id) {
  clearTimeout(runTimer);
  selected = id;
  const r = await api("runs/" + id);
  if (selected !== id) return;
  const curve = r.curve || [];
  $("metrics").innerHTML =
    `<p>${esc(r.status)} · ${esc(r.image || "Awaiting worker")}</p><p>${esc(r.error)}</p>${r.logs ? `<pre>${esc(r.logs)}</pre>` : ""}
 ${curve.length ? `<h3>Early stopping accuracy</h3><svg viewBox="0 0 500 120" width="100%" role="img" aria-label="Epoch accuracy"><path d="M0 60H500" stroke="#353451"/><polyline fill="none" stroke="var(--accent)" stroke-width="3" points="${curve.map((p, i) => (i * 500) / Math.max(1, curve.length - 1) + "," + (110 - p.accuracy * 100)).join(" ")}"/></svg><small>${curve.length} epochs · peak ${pct(Math.max(...curve.map((p) => p.accuracy)))}</small>` : ""}
 <pre>${esc(JSON.stringify(r, null, 2))}</pre><a href="/v1/runs/${id}" download="run-${id}.json">Download run &amp; artifacts ↓</a>`;
  if (!$("detail").open) $("detail").showModal();
  if (["running", "queued"].includes(r.status))
    runTimer = setTimeout(
      action(() => details(id)),
      1600,
    );
}
$("detail").onclose = () => {
  selected = null;
  clearTimeout(runTimer);
};
document.onclick = action(async (e) => {
  const b = e.target.closest("button");
  if (!b) return;
  if (b.dataset.tab) {
    tab = b.dataset.tab;
    render(snapshot);
    document
      .querySelector('[data-tab="' + tab + '"]')
      .focus({ preventScroll: true });
  }
  if (b.hasAttribute("data-close")) b.closest("dialog").close();
  if (b.dataset.id) await load(b.dataset.id);
  if (b.dataset.run) await details(b.dataset.run);
  if (b.dataset.mode)
    edit(await api("sweeps/" + current + "/followup?mode=" + b.dataset.mode));
  if (b.id === "cancel" && confirm("Stop remaining work for this sweep?")) {
    await api("sweeps/" + current + "/cancel", "POST");
    await load();
  }
});
$("create").onclick = () => edit();
$("back").onclick = () => {
  $("edit").hidden = false;
  $("review").hidden = true;
};
$("refresh").onclick = action(() => load());
$("search").oninput = sidebar;
$("templates").onchange = template;
action(async () => {
  catalog = await api("workloads");
  $("templates").innerHTML = catalog
    .map((w) => `<option>${esc(w.name)}</option>`)
    .join("");
  await load();
})();
