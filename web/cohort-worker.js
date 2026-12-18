"use strict";
importScripts("/run-engine.js", "/cohort.js");
self.onmessage = async ({data}) => {
  if (data?.mode === "locked") {
    try {
      importScripts("/release-gate.js");
      const {files, pin} = data;
      const fits = Array.isArray(files) && files.length === ReleaseGate.limits.length &&
        files.every((file, i) => file instanceof Blob && file.size <= ReleaseGate.limits[i]);
      const bytes = fits ? await Promise.all(files.map(async file => new Uint8Array(await file.arrayBuffer()))) : null;
      self.postMessage({locked: await ReleaseGate.review(bytes, pin)});
    } catch { self.postMessage({error:"worker"}); }
    return;
  }
  try {
    if (data.some((file,i) => file.size > (i === 2 ? Cohort.maxPlan : RunEngine.maxBytes))) throw new Error("limit");
    const contents = await Promise.all(data.map(f => f.arrayBuffer()));
    const projected = Cohort.load(...contents.map(b => new TextDecoder("utf-8", {fatal:true}).decode(b)));
    self.postMessage({projected});
  } catch (err) {
    const allowed = ["plan","otlp","limit","reuse","duplicate","cycle","time"];
    self.postMessage({error:allowed.includes(err.message) ? err.message : "format"});
  }
};
