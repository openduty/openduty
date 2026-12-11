import type { Metadata, Viewport } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "OpenDuty",
  description: "On-call and incident response",
  // The manifest is src/app/manifest.webmanifest. iOS ignores its icons and wants this one, and it
  // only delivers push to a page that was added to the Home Screen as a standalone app.
  icons: { apple: "/app/apple-touch-icon.png" },
  appleWebApp: { capable: true, title: "OpenDuty", statusBarStyle: "default" },
};

export const viewport: Viewport = { themeColor: "#2f5cff" };

// Applied before paint so there is no flash. Dark is the default; only an explicit choice of light turns it off.
const themeScript = `try{var t=localStorage.getItem("od.theme");if(t!=="light")document.documentElement.classList.add("dark")}catch(e){}`;

export default function RootLayout({ children }: { children: React.ReactNode }) {
  return (
    <html lang="en" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeScript }} />
      </head>
      <body>{children}</body>
    </html>
  );
}
