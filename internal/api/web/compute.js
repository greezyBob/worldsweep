// Independent from experiment submission. All jobs here are synthetic.
(() => {
  const form = $("scenario");
  $("toggleScenario").onclick = () => {
    const open = form.classList.toggle("expanded");
    $("toggleScenario").textContent = open ? "Collapse" : "Edit scenario";
    $("toggleScenario").setAttribute("aria-expanded", String(open));
  };
  const pools = [
    ["H100", 4, 4],
    ["A100", 8, 2],
  ];
  const teams = ["Vision", "Language", "Research"];
  const policies = {
    strict: [
      "Strict quotas",
      "Each team stays within its quota, even if other GPUs sit idle.",
    ],
    borrow: [
      "Borrow idle GPUs",
      "Teams can use spare capacity. Started jobs keep their GPU until completion or an outage.",
    ],
    reclaim: [
      "Priority reclaim",
      "A team below quota can reclaim a compatible GPU from a lower-priority borrower with checkpoints.",
    ],
  };
  const money = (v) => "$" + v.toFixed(2);
  const time = (m) =>
    m < 60 ? m + "m" : Math.floor(m / 60) + "h " + (m % 60) + "m";
  const number = (k) => form.elements.namedItem(k).valueAsNumber;
  let scenario,
    results,
    devices,
    policy = "reclaim",
    events = [],
    playing,
    focusGPU = 0;
  $("poolFields").innerHTML = pools
    .map(
      ([model, count, rate], i) =>
        `<div class="pool fields"><span>${model}</span><input name="pool${i}" aria-label="${model} count" required type="number" min="1" max="32" value="${count}"/><input name="rate${i}" aria-label="${model} hourly dollars" required type="number" min=".01" max="1000" step=".01" value="${rate}"/></div>`,
    )
    .join("");
  $("quotas").innerHTML = teams
    .map(
      (name, i) =>
        `<label>${name}<input name="quota${i}" type="number" min="1" max="64" required value="4"></label>`,
    )
    .join("");
  const dirty = () => {
    $("draft").textContent = "Compare to apply changes.";
  };
  form.oninput = dirty;
  $("balance").onclick = () => {
    const total = number("pool0") + number("pool1");
    teams.forEach(
      (_, i) =>
        (form.elements["quota" + i].value =
          Math.floor(total / 3) + (i < total % 3 ? 1 : 0)),
    );
    dirty();
  };
  $("expand").onclick = () => {
    form.elements.pool1.value = Math.min(32, number("pool1") + 4);
    dirty();
  };

  // Use a fixed number of draws per job so pool edits don't change demand.
  function build() {
    let seed = number("seed");
    const random = () => (seed = (seed * 16807) % 2147483647) / 2147483647;
    const traffic = form.elements.traffic.value;
    const jobs = Array.from({ length: number("jobs") }, (_, i) => {
      const team =
        traffic === "balanced"
          ? i % 3
          : i < Math.ceil(number("jobs") * 0.5)
            ? 0
            : 1 + (i % 2);
      const urgent = traffic === "urgent" && team !== 0;
      const model = random();
      return {
        team: teams[team],
        model: model < 0.18 ? "H100" : model < 0.4 ? "A100" : "",
        arrival:
          Math.floor(
            random() * (team === 0 || traffic === "balanced" ? 12 : 26),
          ) + (traffic !== "balanced" && team !== 0 ? 12 : 0),
        duration: Math.floor(20 + random() * 70),
        priority: urgent ? 3 : Math.floor(random() * 2) + (team === 0 ? 0 : 1),
        checkpoint: form.elements.checkpoint.checked,
      };
    });
    return {
      pools: pools.map(([model], i) => ({
        model,
        count: number("pool" + i),
        hourly_cents: Math.round(number("rate" + i) * 100),
      })),
      teams: teams.map((name, i) => ({ name, quota: number("quota" + i) })),
      jobs,
      budget_cents: Math.round((number("budget") || 0) * 100),
      outage: form.elements.failure.checked
        ? { gpu: 0, start: 20, end: 50 }
        : undefined,
    };
  }
  function stop() {
    clearInterval(playing);
    playing = null;
    $("play").textContent = "▶ Play";
  }
  function selected() {
    return results.find((r) => r.policy === policy);
  }
  async function compare() {
    if ($("simulate").disabled) return;
    stop();
    $("simError").textContent = "";
    if (!form.reportValidity()) return;
    const input = build();
    $("simulate").disabled = true;
    try {
      const response = await api("simulations", "POST", input);
      results = response;
      scenario = input;
      devices = scenario.pools.flatMap((p) =>
        Array.from({ length: p.count }, (_, i) => ({
          ...p,
          name: p.model + "-" + String(i + 1).padStart(2, "0"),
        })),
      );
      focusGPU = 0;
      $("jobFilter").value = "";
      $("downloadSim").disabled = false;
      $("replay").hidden = false;
      $("draft").textContent =
        JSON.stringify(build()) === JSON.stringify(input)
          ? ""
          : "Compare to apply changes.";
      if (form.classList.contains("expanded") && !$("draft").textContent)
        $("toggleScenario").click();
      showPolicy(15);
    } catch (err) {
      $("simError").textContent = err.message;
    } finally {
      $("simulate").disabled = false;
    }
  }
  function showPolicy(minute) {
    stop();
    const r = selected();
    $("policies").innerHTML = results
      .map(
        (item) =>
          `<button data-policy="${item.policy}" aria-pressed="${item.policy === policy}"><strong>${policies[item.policy][0]}</strong><b>${time(item.end)}</b><small>${item.stop === "budget" ? "Budget stop" : "Makespan"} · ${item.completed}/${scenario.jobs.length} done</small><small>${money(item.cost_usd)} · ${item.mean_first_wait_minutes == null ? "no starts" : item.mean_first_wait_minutes.toFixed(1) + "m avg wait"}</small></button>`,
      )
      .join("");
    $("explain").textContent =
      policies[policy][1] + " " + r.preemptions + " preemptions in total.";
    const o = scenario.outage;
    events = Array.from(
      new Set([
        0,
        r.end,
        ...r.segments.flatMap((s) => [s.start, s.end]),
        ...scenario.jobs.map((j) => j.arrival),
        ...(o ? [o.start, o.end] : []),
      ]),
    )
      .filter((t) => t <= r.end)
      .sort((a, b) => a - b);
    $("position").max = r.end;
    $("position").disabled = r.end === 0;
    $("play").disabled = r.end === 0;
    draw(Math.min(minute, r.end));
  }
  const jobName = (i) => "J" + String(i + 1).padStart(3, "0");
  const shade = (team) =>
    ["var(--accent)", "var(--mint)", "#f3bf75"][teams.indexOf(team)];
  function mapGPU(active, offline) {
    const html = [];
    let offset = 0;
    scenario.pools.forEach((pool, i) => {
      const radius = i ? 43 : 24;
      html.push(`<div class="ring" style="width:${radius * 2}%"></div>`);
      for (let k = 0; k < pool.count; k++) {
        const g = offset + k;
        const angle =
          (2 * Math.PI * k) / pool.count - Math.PI / 2 + (i === 0 ? 0.45 : 0);
        const name = devices[g].name;
        const seg = active.get(g);
        const team = seg ? scenario.jobs[seg.job].team : "";
        const state =
          offline === g
            ? "Offline"
            : team
              ? team + " · " + jobName(seg.job)
              : "Idle";
        const tone = offline === g ? "#ed5976" : team ? shade(team) : "#667086";
        html.push(
          `<button class="node" style="left:${50 + Math.cos(angle) * radius}%;top:${50 + Math.sin(angle) * radius}%;--tone:${tone};width:${Math.min(9, (4.6 * radius) / pool.count)}%" aria-pressed="${focusGPU === g}" aria-label="${name} · ${state}" title="${name} · ${state}" data-gpu="${g}"></button>`,
        );
      }
      offset += pool.count;
    });
    $("orbit").innerHTML =
      html.join("") + `<strong>${active.size}<small>active</small></strong>`;
    $("mapKey").textContent = scenario.pools
      .map((p) => p.count + " × " + p.model)
      .join(" · ");
    const target = active.get(focusGPU);
    $("inspect").textContent =
      devices[focusGPU].name +
      " · " +
      (focusGPU === offline
        ? "Offline"
        : target
          ? scenario.jobs[target.job].team +
            " · " +
            jobName(target.job) +
            " · " +
            target.reason +
            " at " +
            time(target.end)
          : "Idle");
  }
  function draw(t) {
    const r = selected();
    const o = scenario.outage;
    const offline = o && t >= o.start && t < o.end ? o.gpu : -1;
    const active = new Map(),
      running = new Map(),
      last = new Map();
    let cost = 0,
      completed = 0;
    for (const seg of r.segments) {
      if (seg.start > t) continue;
      cost +=
        ((Math.min(t, seg.end) - seg.start) * devices[seg.gpu].hourly_cents) /
        6000;
      if (seg.end <= t) {
        last.set(seg.job, seg);
        if (seg.reason === "completed") completed++;
      } else {
        active.set(seg.gpu, seg);
        running.set(seg.job, seg);
      }
    }
    const allocated = teams.map(
      (team) =>
        Array.from(active.values()).filter(
          (seg) => scenario.jobs[seg.job].team === team,
        ).length,
    );
    $("position").value = t;
    $("timestamp").textContent =
      time(t) +
      " / " +
      time(r.end) +
      (r.stop === "budget" && t === r.end ? " · Budget stop" : "");
    $("nextEvent").disabled = t === r.end;
    mapGPU(active, offline);
    $("shares").innerHTML = scenario.teams
      .map(({ name, quota }, i) => {
        const used = allocated[i];
        const over = used - quota;
        return `<div class="team" style="--tone:${shade(name)}"><div class="row"><span><span class="dot"></span> ${name}</span><b>${used} / ${quota}</b></div><div class="capacity"><i style="width:${(100 * used) / devices.length}%"></i><span style="left:${(100 * quota) / devices.length}%"></span></div><small>${over > 0 ? "Borrowing " + over : over === 0 ? "At quota" : -over + " below quota"}</small></div>`;
      })
      .join("");
    let waiting = 0;
    const rows = scenario.jobs.map((j, i) => {
      const prior = last.get(i),
        seg = running.get(i);
      let state, reason;
      if (prior?.reason === "completed") {
        state = "Complete";
        reason = "Finished at " + time(prior.end);
      } else if (seg) {
        state = "Running";
        reason = devices[seg.gpu].name + " · since " + time(seg.start);
      } else if (t === r.end && r.stop === "budget") {
        state = "Stopped";
        reason = "Budget limit";
      } else if (j.arrival > t) {
        state = "Upcoming";
        reason = "Arrives at " + time(j.arrival);
      } else {
        state = "Waiting";
        waiting++;
        const k = teams.indexOf(j.team);
        if (policy === "strict" && allocated[k] >= scenario.teams[k].quota)
          reason = "Team quota reached";
        else if (j.model) reason = "Needs a free " + j.model;
        else reason = "No free GPU";
        if (prior)
          reason =
            (prior.reason === "outage" ? "Outage" : "Preempted") +
            (j.checkpoint ? " · resume" : " · restart") +
            " · " +
            reason;
      }
      if ($("jobFilter").value && $("jobFilter").value !== state) return "";
      return `<tr><td>${jobName(i)}</td><td>${j.team}</td><td>${j.model || "Any"}</td><td>P${j.priority}</td><td>${time(j.duration)}</td><td>${state}</td><td>${reason}</td></tr>`;
    });
    $("jobList").innerHTML =
      `<table><thead><tr><th>Job</th><th>Team</th><th>GPU</th><th>Priority</th><th>Duration</th><th>State</th><th>Details</th></tr></thead><tbody>${rows.join("") || '<tr><td colspan="7">No jobs in this state.</td></tr>'}</tbody></table>`;
    $("counters").innerHTML = [
      [
        "Allocated",
        active.size + " / " + (devices.length - (offline >= 0 ? 1 : 0)),
      ],
      ["Waiting", waiting],
      ["Complete", completed],
      ["Cost so far", money(cost)],
    ]
      .map(([k, v]) => `<div><small>${k}</small><b>${v}</b></div>`)
      .join("");
    if (t >= r.end) stop();
  }
  const minute = () => $("position").valueAsNumber;
  $("policies").onclick = (e) => {
    const button = e.target.closest("button");
    if (button) {
      policy = button.dataset.policy;
      showPolicy(minute());
      $("policies")
        .querySelector('[aria-pressed="true"]')
        .focus({ preventScroll: true });
    }
  };
  $("position").oninput = () => {
    stop();
    draw(minute());
  };
  $("jobFilter").onchange = () => draw(minute());
  $("orbit").onclick = (e) => {
    const b = e.target.closest("button");
    if (b) {
      focusGPU = Number(b.dataset.gpu);
      draw(minute());
      $("orbit")
        .querySelector('[aria-pressed="true"]')
        .focus({ preventScroll: true });
    }
  };
  const advance = () =>
    draw(events.find((t) => t > minute()) ?? selected().end);
  $("nextEvent").onclick = () => {
    stop();
    advance();
  };
  $("play").onclick = () => {
    if (playing) return stop();
    if (minute() >= selected().end) draw(0);
    $("play").textContent = "Ⅱ Pause";
    playing = setInterval(advance, 750);
  };
  $("downloadSim").onclick = () => {
    const href = URL.createObjectURL(
      new Blob([JSON.stringify({ scenario, results }, null, 2)], {
        type: "application/json",
      }),
    );
    const a = document.createElement("a");
    a.href = href;
    a.download = "worldsweep-simulation.json";
    a.click();
    setTimeout(() => URL.revokeObjectURL(href), 1000);
  };
  form.onsubmit = (e) => {
    e.preventDefault();
    compare();
  };
  form.onreset = () => {
    policy = "reclaim";
    setTimeout(compare, 0);
  };
  function route() {
    const compute = location.hash === "#/compute";
    $("create").hidden = compute;
    $("experiments").hidden = compute;
    $("compute").hidden = !compute;
    document
      .querySelectorAll(".views a")
      .forEach((a, i) =>
        a.setAttribute("aria-current", String(i === Number(compute))),
      );
    document.title = "Worldsweep · " + (compute ? "Compute" : "Experiments");
    window.scrollTo(0, 0);
    if (compute && !results) compare();
    if (!compute) stop();
  }
  addEventListener("hashchange", route);
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) stop();
  });
  route();
})();
