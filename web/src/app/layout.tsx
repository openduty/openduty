import type { Metadata } from "next";
import "./globals.css";

export const metadata: Metadata = {
  title: "OpenDuty",
  description: "On-call and incident response",
};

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
