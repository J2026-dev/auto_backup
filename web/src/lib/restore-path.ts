// Same destination rules as protocol.ValidateRestorePaths on the Master and Agent.
export function validRestoreTarget(path: string) {
  const parts = path.split("/");
  return path.startsWith("/") && path.trim() === path && !/[\0\r\n]/.test(path) &&
    parts.some(Boolean) && !parts.some((part) => part === "." || part === "..");
}
