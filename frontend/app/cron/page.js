import { AppShell } from "../../components/layout/app-shell";
import { CronPanel } from "../../components/cron-panel";

export default function CronPage() {
  return <AppShell title="Scheduled tasks" subtitle="Run commands on a schedule for your websites."><CronPanel /></AppShell>;
}
