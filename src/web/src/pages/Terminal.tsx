import { useParams } from "react-router-dom";
import TerminalPanel from "../components/TerminalPanel";

/** 独立路由 Web Terminal（/terminal/:id），复用统一 Obsidian TerminalPanel。 */
export default function TerminalPage() {
  const { id = "" } = useParams<{ id: string }>();
  if (!id) return null;
  return <TerminalPanel nodeId={id} />;
}
