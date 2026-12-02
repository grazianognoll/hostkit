import { AppShell } from "../../components/layout/app-shell";
import { BackupPanel } from "../../components/backup-panel";

export default function BackupsPage() {
  return <AppShell title="Backups" subtitle="Save and restore copies of your websites, databases, and mail."><BackupPanel /></AppShell>;
}
