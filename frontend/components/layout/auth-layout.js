import { ThemePicker } from "./theme";
import { Icon } from "../ui/icons";

export function Brand() {
  return <span className="brand"><span className="brand-mark"><Icon name="grid" size={18} /></span>HostKit</span>;
}

export function AuthLayout({ title, subtitle, children }) {
  return <div className="auth-layout">
    <a className="skip-link" href="#main">Skip to content</a>
    <header className="auth-bar"><Brand /><ThemePicker /></header>
    <main id="main" tabIndex={-1} className="auth-card">
      <header className="auth-heading"><h1>{title}</h1>{subtitle && <p>{subtitle}</p>}</header>
      {children}
    </main>
  </div>;
}
