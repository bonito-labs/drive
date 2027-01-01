(() => {
  const stages = {
    activity: {
      title: "Claude used the wrong price",
      summary: "Claude changed $29 to $49 in six files. Maya then edited one of them, Launch plan.md, to move the launch to May 14.",
      columns: ["Original", "Current"],
      action: "Preview undo",
      next: "preview",
    },
    preview: {
      title: "Undo Claude’s session?",
      summary: "All six prices will return to $29. Maya edited a different line in the launch plan, so her new date will stay.",
      columns: ["Current", "After undo"],
      action: "Undo session",
      next: "result",
    },
    result: {
      title: "Six prices restored",
      summary: "The price is back to $29 across the folder. Maya’s change to the launch date is still there. Launch day is May 14.",
      columns: ["Before undo", "Saved"],
      action: "Try again",
      next: "activity",
    },
  };
  const files = ["Launch plan.md", "Pricing.md", "FAQ.md", "Press kit.md", "Newsletter.md", "Sales brief.md"];
  const get = (id) => document.getElementById(id);
  // The desktop console has no browser Back button. Only link to a drive
  // on this console, never to an arbitrary address from the fragment.
  const drive = location.hash.slice(1);
  if (location.pathname === "/demo/" && /^drv_[a-zA-Z0-9_-]+$/.test(drive)) {
    get("start").href = `/files/${drive}`;
    get("start").textContent = "Back to your drive →";
  }
  const table = document.querySelector("tbody");
  const addRow = (label, before, after, date = false) => {
    const row = table.insertRow();
    if (date) row.className = "date";
    const name = document.createElement("th");
    name.scope = "row";
    name.textContent = label;
    row.append(name);
    row.insertCell().textContent = before;
    row.insertCell().textContent = after;
  };

  function show(stage) {
    const step = stages[stage];
    get("demo").dataset.stage = stage;
    get("title").textContent = step.title;
    get("summary").textContent = step.summary;
    get("before").textContent = step.columns[0];
    get("after").textContent = step.columns[1];
    get("next").textContent = step.action;
    get("cancel").hidden = stage !== "preview";
    table.replaceChildren();
    const original = stage === "activity";
    for (const file of files) {
      addRow(file, original ? "$29" : "$49", original ? "$49" : "$29");
      if (file === "Launch plan.md") addRow("Maya’s date", original ? "May 7" : "May 14", "May 14", true);
    }
  }

  get("next").addEventListener("click", () => show(stages[get("demo").dataset.stage].next));
  get("cancel").addEventListener("click", () => {
    show("activity");
    get("next").focus();
  });
  show("activity");
  get("demo").hidden = false;
})();
