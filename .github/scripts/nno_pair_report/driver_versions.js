function driverTagParts(tag) {
  const match = /^doca(\d+(?:\.\d+)+)-(.+)$/.exec(tag);
  return match ? {doca: match[1], driver: match[2]} : null;
}

function nnoDocaVersion(mode, pair) {
  return mode === "signed" ? driverTagParts(pair?.nno_default_ofed_version)?.doca : "";
}
