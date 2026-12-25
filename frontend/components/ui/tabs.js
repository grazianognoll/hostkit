"use client";

import { useId, useState } from "react";

export function Tabs({ tabs, label, onSelect, initialLabel }) {
  const id = useId();
  const start = Math.max(0, tabs.findIndex((tab) => tab.label === initialLabel));
  const [selected, setSelected] = useState(start);
  function select(index) {
    setSelected(index);
    onSelect?.(tabs[index].label);
  }
  function onKey(event) {
    const next = { ArrowLeft: (selected + tabs.length - 1) % tabs.length, ArrowRight: (selected + 1) % tabs.length,
      Home: 0, End: tabs.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    select(next);
    event.currentTarget.children[next]?.focus();
  }
  return <div>
    <div className="ui-tabs" role="tablist" aria-label={label} onKeyDown={onKey}>
      {tabs.map((tab, index) => <button type="button" role="tab" key={tab.label} id={`${id}-tab-${index}`}
        aria-controls={`${id}-panel-${index}`} aria-selected={selected === index} tabIndex={selected === index ? 0 : -1}
        onClick={() => select(index)}>{tab.label}</button>)}
    </div>
    {tabs.map((tab, index) => <div key={tab.label} role="tabpanel" id={`${id}-panel-${index}`}
      aria-labelledby={`${id}-tab-${index}`} hidden={selected !== index} tabIndex={0}>{tab.content}</div>)}
  </div>;
}
