import "./globals.css";
import { Providers } from "../components/layout/providers";

export const metadata = {
  title: { default: "HostKit", template: "%s · HostKit" },
  description: "Hosting control panel",
};

export const viewport = {
  width: "device-width", initialScale: 1, colorScheme: "light dark",
  themeColor: [
    { media: "(prefers-color-scheme: light)", color: "#f3f5fa" },
    { media: "(prefers-color-scheme: dark)", color: "#101525" },
  ],
};

const themeBootstrap = 'try{var t=localStorage.getItem("hostkit-theme");document.documentElement.dataset.theme=/^(light|dark|system)$/.test(t)?t:"system"}catch{}';

export default function RootLayout({ children }) {
  return <html lang="en" suppressHydrationWarning>
    <head><script dangerouslySetInnerHTML={{ __html: themeBootstrap }} /></head>
    <body><Providers>{children}</Providers></body>
  </html>;
}
