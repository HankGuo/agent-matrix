"use strict";
importScripts("/run-engine.js", "/cohort.js");
self.onmessage = async ({data}) => {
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
