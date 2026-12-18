import { useEffect, useState } from "react";
import { Outlet } from "react-router-dom";
import CommandPalette from "./components/CommandPalette";
import Sidebar from "./components/Sidebar";

/** Layout shell: collapsible Obsidian sidebar + global ⌘K command palette + routed content area. */
export default function App() {
  const [paletteOpen, setPaletteOpen] = useState(false);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setPaletteOpen((open) => !open);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  return (
    <div className="shell">
      <Sidebar onOpenPalette={() => setPaletteOpen(true)} />
      <main className="content">
        <Outlet />
      </main>
      {paletteOpen && <CommandPalette onClose={() => setPaletteOpen(false)} />}
    </div>
  );
}
