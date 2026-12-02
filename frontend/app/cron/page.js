import { AppShell } from "../../components/layout/app-shell";
import { CronPanel } from "../../components/cron-panel";

export default function CronPage() {
  return <AppShell title="Cron jobs"><CronPanel /></AppShell>;
}
