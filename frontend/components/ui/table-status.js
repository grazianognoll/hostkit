export function TableEmpty({ cols, message }) {
  return (
    <tr>
      <td colSpan={cols} style={{ textAlign: "center", padding: "2rem", opacity: 0.6 }}>
        {message || "No items yet"}
      </td>
    </tr>
  );
}

export function TableLoading({ cols }) {
  return (
    <tr>
      <td colSpan={cols} style={{ textAlign: "center", padding: "2rem", opacity: 0.6 }}>
        Loading...
      </td>
    </tr>
  );
}
