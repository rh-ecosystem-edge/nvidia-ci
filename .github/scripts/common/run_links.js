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
  loadPublishedRuns().then(runs => {
    const run = runs?.[id];
    if (run?.operator !== configuredOperator) return;
    const href = `runs/${configuredOperator}/${id}/`;
    if (parent.tagName === "A") {
      parent.href = href;
      parent.querySelector("[data-published-run-tooltip]")?.append(" · View configuration");
      return;
    }
    const link = document.createElement("a");
    link.href = href;
    link.textContent = "View configuration";
    const container = document.createElement("span");
    container.append(" · ", link);
    parent.append(container);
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
