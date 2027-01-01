export const passwordHint = "新密码须为 12 到 72 字节（按 UTF-8 计算）";

export function validNewPassword(password: string): boolean {
  const bytes = new TextEncoder().encode(password).length;
  return bytes >= 12 && bytes <= 72;
}
