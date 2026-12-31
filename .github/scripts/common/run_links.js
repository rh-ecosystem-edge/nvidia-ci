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

function addPublishedRunLink(parent, buildIds, operator = "nno", label = "View configuration") {
  const ids = String(buildIds ?? "").split(" ").filter(id => /^[0-9]+$/.test(id));
  const configuredOperator = String(operator || "nno");
  if (!ids.length) return;
  if (!["nno", "gpu"].includes(configuredOperator)) return;
  const container = document.createElement("span");
  parent.append(container);
  loadPublishedRuns().then(runs => {
    const id = ids.find(id => runs?.[id]?.operator === configuredOperator);
    if (!id) return;
    const link = document.createElement("a");
    link.href = `runs/${configuredOperator}/${id}/`;
    link.textContent = label;
    container.append(" · ", link);
  });
}

function decoratePublishedRunLinks() {
  document.querySelectorAll("[data-published-run-id], [data-published-bundle-run-ids]").forEach(parent => {
    const bundleIds = parent.dataset.publishedBundleRunIds;
    addPublishedRunLink(
      parent,
      bundleIds ?? parent.dataset.publishedRunId,
      parent.dataset.publishedRunOperator || "nno",
      bundleIds ? "View bundle configuration" : undefined
    );
  });
}
