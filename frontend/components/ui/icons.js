const paths = {
  home: "M3 10l9-7 9 7v10H3z M9 20v-7h6v7",
  globe: "M2 12h20 M12 2c5 5 5 15 0 20-5-5-5-15 0-20 M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20",
  database: "M4 6c0-5 16-5 16 0s-16 5-16 0v12c0 5 16 5 16 0V6 M4 12c0 5 16 5 16 0",
  mail: "M3 5h18v14H3z M3 6l9 7 9-7",
  arrow: "M4 12h15m-6-6 6 6-6 6",
  archive: "M3 4h18v5H3z M5 9v11h14V9 M10 13h4",
  card: "M3 5h18v14H3z M3 10h18m-14 5h4",
  user: "M4 21v-2a8 5 0 0 1 16 0v2 M12 12a4 4 0 1 0 0-8 4 4 0 0 0 0 8",
  shield: "M12 2l8 4v6c0 5-8 10-8 10S4 17 4 12V6z M9 12l2 2 4-4",
  key: "M15 3a5 5 0 0 0-4 8L3 19v2h4l2-2v-2h2l3-3a5 5 0 1 0 1-11z M16 7h.01",
  activity: "M2 12h5l3-7 4 14 3-7h5",
  grid: "M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z",
  check: "m5 12 4 4L19 6",
  warning: "M12 3 2 21h20z M12 9v5m0 3h.01",
  info: "M12 2a10 10 0 1 0 0 20 10 10 0 0 0 0-20 M12 11v5m0-8h.01",
  minus: "M5 12h14",
  menu: "M4 6h16M4 12h16M4 18h16",
  close: "m6 6 12 12M18 6 6 18",
  chevron: "m6 9 6 6 6-6",
  copy: "M8 8h12v13H8z M16 8V3H3v13h5",
  eye: "M2 12s4-7 10-7 10 7 10 7-4 7-10 7S2 12 2 12z M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6",
  eyeOff: "M3 3l18 18 M9 5a12 12 0 0 1 3 0c6 0 10 7 10 7a17 17 0 0 1-3 4 M6 7a18 18 0 0 0-4 5s4 7 10 7a10 10 0 0 0 4-1",
  theme: "M12 3v2m0 14v2M3 12h2m14 0h2M6 6l1 1m10 10 1 1M18 6l-1 1M7 17l-1 1 M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8",
  spinner: "M12 3a9 9 0 1 1-9 9",
};

export function Icon({ name, size = 18, className }) {
  return <svg className={className} aria-hidden="true" width={size} height={size} viewBox="0 0 24 24" fill="none"
    stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
    <path d={paths[name] || paths.info} />
  </svg>;
}

export function Spinner() {
  return <Icon name="spinner" className="ui-spinner" size={16} />;
}
