export default function contractSummary(text) {
  try {
    const fact = JSON.parse(text);
    if (fact.format === "coord-fact-v1" && fact.kind === "wire_unit" && typeof fact.field === "string" && typeof fact.wire_unit === "string") {
      const units = {seconds:"秒", minutes:"分钟", milliseconds:"毫秒"};
      const unit = units[fact.wire_unit] || fact.wire_unit;
      if (fact.role === "producer") return `${fact.field} 按${unit}传输`;
      if (fact.role === "consumer") return `${fact.field} 按${unit}接收`;
    }
    if (fact.format === "coord-fact-v1" && fact.kind === "wire_enum" && Array.isArray(fact.values) && fact.values.every(x => typeof x === "string")) {
      if (fact.role === "producer") return `${fact.field} 可返回 · ${fact.values.join("、")}`;
      if (fact.role === "consumer") return `${fact.field} 可接收 · ${fact.values.join("、")}`;
    }
  } catch { /* Free-text rules are already readable. */ }
  return "";
}
