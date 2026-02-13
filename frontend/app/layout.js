import { Space_Grotesk } from "next/font/google";
import "./globals.css";

export const metadata = {
  title: "HostKit",
  description: "Hosting control panel"
};

const space = Space_Grotesk({
  subsets: ["latin"],
  variable: "--font-space"
});

export default function RootLayout({ children }) {
  return (
    <html lang="en">
      <body className={space.className}>{children}</body>
    </html>
  );
}
