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

function addPublishedRunLink(parent, buildId, {label = "View configuration", separator = " · "} = {}) {
  const id = String(buildId ?? "");
  if (!/^[0-9]+$/.test(id)) return;
  const container = document.createElement("span");
  parent.append(container);
  loadPublishedRuns().then(runs => {
    const run = runs?.[id];
    if (run?.operator !== "nno") return;
    const link = document.createElement("a");
    link.href = `runs/nno/${encodeURIComponent(id)}/`;
    link.textContent = label;
    container.append(separator, link);
  });
}
