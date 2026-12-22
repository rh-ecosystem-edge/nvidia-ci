let publishedRuns;

function loadPublishedRuns() {
  return publishedRuns ||= fetch("runs/index.json", {cache: "no-cache"})
    .then(response => response.ok ? response.json() : {})
    .catch(() => ({}));
}

function showPublishedRunIndex() {
  const link = document.querySelector("[data-operator-runs-index]");
  if (link) loadPublishedRuns().then(runs => { link.hidden = !Object.keys(runs ?? {}).length; });
}

function addPublishedRunLinks(target, buildId, {label = "View configuration", prefix = ""} = {}) {
  buildId = String(buildId);
  if (!/^[0-9]+$/.test(buildId)) return;

  loadPublishedRuns().then(runs => {
    const run = runs?.[buildId];
    if (!run || !["gpu", "nno"].includes(run.operator)) return;

    const url = `runs/${run.operator}/${buildId}/`;
    const link = document.createElement("a");
    link.href = url;
    link.textContent = run.has_yaml ? label : "View run";
    if (run.has_yaml || !target.childElementCount) {
      target.replaceChildren(prefix, link);
    } else {
      target.append(" · ", link);
    }
    const packageUrl = run.package_url?.startsWith("https://github.com/") ? run.package_url : null;
    if (run.package_ref && (run.package_public === true || packageUrl)) {
      const archive = document.createElement("a");
      archive.href = packageUrl ?? `${url}#package`;
      archive.textContent = "Package";
      target.append(" · ", archive);
    }
  });
}
