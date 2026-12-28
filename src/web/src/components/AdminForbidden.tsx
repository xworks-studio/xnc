export default function AdminForbidden({ title }: { title: string }) {
  return (
    <div className="page-stack">
      <h1>{title}</h1>
      <div className="card">
        <p className="dim" style={{ margin: 0 }}>
          Admin access required.
        </p>
      </div>
    </div>
  );
}
