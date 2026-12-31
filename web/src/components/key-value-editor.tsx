import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Plus, Trash2 } from "lucide-react";

interface KeyValueEditorProps {
  value: Record<string, string>;
  onChange: (value: Record<string, string>) => void;
}

export function KeyValueEditor({ value, onChange }: KeyValueEditorProps) {
  const entries = Object.entries(value);

  const handleKeyChange = (oldKey: string, newKey: string) => {
    if (oldKey === newKey) return;
    const newValue = { ...value };
    const val = newValue[oldKey];
    delete newValue[oldKey];
    newValue[newKey] = val;
    onChange(newValue);
  };

  const handleValueChange = (key: string, newVal: string) => {
    onChange({ ...value, [key]: newVal });
  };

  const handleRemove = (key: string) => {
    const newValue = { ...value };
    delete newValue[key];
    onChange(newValue);
  };

  const handleAdd = () => {
    let key = "new_key";
    let i = 1;
    while (key in value) {
      key = `new_key_${i++}`;
    }
    onChange({ ...value, [key]: "" });
  };

  return (
    <div className="space-y-2">
      {entries.map(([k, v]) => (
        <div key={k} className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)_auto]">
          <Input
            value={k}
            onChange={(e) => handleKeyChange(k, e.target.value)}
            aria-label="配置键"
            placeholder="Key"
            className="font-mono text-sm"
          />
          <Input
            value={v}
            onChange={(e) => handleValueChange(k, e.target.value)}
            aria-label={`配置值 ${k}`}
            placeholder="Value"
            className="font-mono text-sm"
            type={k.includes("password") || k.includes("secret") || k.includes("key") ? "password" : "text"}
          />
          <Button
            type="button"
            aria-label={`删除配置项 ${k}`}
            variant="ghost"
            size="icon"
            onClick={() => handleRemove(k)}
            className="col-start-2 row-span-2 row-start-1 text-muted-foreground hover:text-destructive sm:col-start-3 sm:row-span-1"
          >
            <Trash2 className="h-4 w-4" />
          </Button>
        </div>
      ))}
      <Button
        type="button"
        variant="secondary"
        size="sm"
        onClick={handleAdd}
        className="w-full"
      >
        <Plus className="size-4" /> 添加配置项
      </Button>
    </div>
  );
}
