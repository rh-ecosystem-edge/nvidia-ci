showPublishedRunIndex();

function addGatherLinks(parent, run, link, text) {
  for (const gather of run.must_gathers || []) {
    text(parent, "span", " · ");
    link(parent, `Live NicClusterPolicy (${gather.step})`, gather.url);
  }
  const published = text(parent, "span", "");
  addPublishedRunLinks(published, run.build_id, {prefix: " · "});
}
