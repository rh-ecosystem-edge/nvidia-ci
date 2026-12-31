let publishedRuns;

function loadPublishedRuns() {
  if (!publishedRuns) {
    publishedRuns = fetch("runs/index.json", {cache: "no-cache"})
      .then(response => {
        if (response.status === 404) return {};
        if (!response.ok) {
          console.error(`Unable to load published runs (HTTP ${response.status}).`);
          return {};
        }
        return response.json();
      })
      .catch(error => {
        console.error("Unable to load published runs.", error);
        return {};
      });
  }
  return publishedRuns;
}

function showPublishedRunIndex() {
  const link = document.querySelector("[data-operator-runs-index]");
  if (!link) return;
  loadPublishedRuns().then(runs => {
    link.hidden = !runs || typeof runs !== "object" || !Object.keys(runs).length;
  });
}

function addPublishedRunLink(parent, buildId, operator = "nno") {
  const id = String(buildId ?? "");
  const configuredOperator = String(operator || "nno");
  if (!/^[0-9]+$/.test(id)) return;
  if (!["nno", "gpu"].includes(configuredOperator)) return;
  const container = document.createElement("span");
  parent.append(container);
  loadPublishedRuns().then(runs => {
    const run = runs?.[id];
    if (run?.operator !== configuredOperator) return;
    const link = document.createElement("a");
    link.href = `runs/${configuredOperator}/${id}/`;
    link.className = "configuration-link";
    link.textContent = "View configuration";
    container.append(" · ", link);
    const row = parent.closest?.("[data-published-run-row]");
    if (row) row.hidden = false;
  });
}

function decoratePublishedRunLinks() {
  document.querySelectorAll("[data-published-run-id]").forEach(parent => {
    addPublishedRunLink(
      parent,
      parent.dataset.publishedRunId,
      parent.dataset.publishedRunOperator || "nno"
    );
  });
}
