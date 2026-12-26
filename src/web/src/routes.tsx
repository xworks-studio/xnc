import { lazy, Suspense } from "react";
import { Navigate, Route, Routes } from "react-router-dom";
import App from "./App";
import { LoginGuard } from "./auth";

const Login = lazy(() => import("./pages/Login"));
const Download = lazy(() => import("./pages/Download"));
const Clusters = lazy(() => import("./pages/Clusters"));
const Nodes = lazy(() => import("./pages/Nodes"));
const NodeDetail = lazy(() => import("./pages/NodeDetail"));
const Terminal = lazy(() => import("./pages/Terminal"));
const Users = lazy(() => import("./pages/Users"));
const Audit = lazy(() => import("./pages/Audit"));
const Releases = lazy(() => import("./pages/Releases"));
const Profile = lazy(() => import("./pages/Profile"));
const Monitor = lazy(() => import("./pages/Monitor"));
const DesktopLive = lazy(() => import("./pages/DesktopLive"));

function PageFallback() {
  return (
    <div className="loading" style={{ padding: 24 }}>
      Loading…
    </div>
  );
}

export function AppRoutes() {
  return (
    <Suspense fallback={<PageFallback />}>
      <Routes>
        <Route path="/login" element={<Login />} />
        <Route path="/download" element={<Download />} />
        <Route
          path="/"
          element={
            <LoginGuard>
              <App />
            </LoginGuard>
          }
        >
          <Route index element={<Navigate to="/nodes" replace />} />
          <Route path="/clusters" element={<Clusters />} />
          <Route path="/nodes" element={<Nodes />} />
          <Route path="/nodes/:id" element={<NodeDetail />} />
          <Route path="/terminal/:id" element={<Terminal />} />
          <Route path="/users" element={<Users />} />
          <Route path="/audit" element={<Audit />} />
          <Route path="/releases" element={<Releases />} />
          <Route path="/profile" element={<Profile />} />
          <Route path="/monitor" element={<Monitor />} />
        </Route>
        <Route
          path="/screen/:nodeId"
          element={
            <LoginGuard>
              <DesktopLive />
            </LoginGuard>
          }
        />
        <Route
          path="/desktop/:nodeId"
          element={
            <LoginGuard>
              <DesktopLive />
            </LoginGuard>
          }
        />
      </Routes>
    </Suspense>
  );
}
