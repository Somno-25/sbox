import React, { useMemo, useState } from "react";
import { Check, Copy, ShieldCheck, Terminal } from "lucide-react";
import { api, ApiError } from "@/lib/api";
import { getBasePath } from "@/lib/basePath";
import { copyToClipboard } from "@/lib/clipboard";
import { useNode } from "@/contexts/NodeContext";
import { useToast } from "@/components/ui/Toast";
import {
  Button,
  Disclosure,
  Field,
  Input,
  Modal,
  Switch,
} from "@/components/ui/primitives";
import type { NodeView } from "@/types/api";

export interface OnboardingCreds {
  nodeName: string;
  token: string;
  installCommand: string;
}

interface AddNodeModalProps {
  open: boolean;
  onClose: () => void;
  onCreated?: (node: NodeView) => void;
  externalOnboarding?: OnboardingCreds | null;
  onCloseExternalOnboarding?: () => void;
}

export function AddNodeModal({
  open,
  onClose,
  onCreated,
  externalOnboarding = null,
  onCloseExternalOnboarding,
}: AddNodeModalProps) {
  const { refreshNodes } = useNode();
  const toast = useToast();

  const [addName, setAddName] = useState("");
  const [addIpv4, setAddIpv4] = useState("");
  const [addIpv6, setAddIpv6] = useState("");
  const [addNote, setAddNote] = useState("");
  const [creating, setCreating] = useState(false);

  const [internalOnboarding, setInternalOnboarding] = useState<OnboardingCreds | null>(null);
  const [appendInsecure, setAppendInsecure] = useState(false);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  const activeOnboarding = externalOnboarding ?? internalOnboarding;

  const closeOnboarding = () => {
    setInternalOnboarding(null);
    setAppendInsecure(false);
    onCloseExternalOnboarding?.();
  };

  const copyValue = async (key: string, val: string, label: string) => {
    const ok = await copyToClipboard(val);
    if (ok) {
      setCopiedKey(key);
      toast.info(`已复制${label}`);
      window.setTimeout(() => setCopiedKey(null), 1600);
    } else {
      toast.error("复制失败");
    }
  };

  const handleCreateNode = async (e: React.FormEvent) => {
    e.preventDefault();
    const trimmed = addName.trim();
    if (!trimmed) {
      toast.error("请输入节点名称");
      return;
    }
    setCreating(true);
    try {
      const res = await api.createNode({
        name: trimmed,
        public_ipv4: addIpv4.trim() || undefined,
        public_ipv6: addIpv6.trim() || undefined,
        note: addNote.trim() || undefined,
      });
      onClose();
      setAddName("");
      setAddIpv4("");
      setAddIpv6("");
      setAddNote("");
      setAppendInsecure(false);
      setInternalOnboarding({
        nodeName: res.node.name,
        token: res.token,
        installCommand: res.install_command,
      });
      toast.success("已创建远程节点", res.node.name);
      await refreshNodes();
      onCreated?.(res.node);
    } catch (err) {
      toast.error("添加节点失败", err instanceof ApiError ? err.message : undefined);
    } finally {
      setCreating(false);
    }
  };

  const onboardingCommands = useMemo(() => {
    if (!activeOnboarding) return null;
    const baseCmd = activeOnboarding.installCommand.trim();
    const installCmd =
      appendInsecure && !baseCmd.includes("--insecure")
        ? `${baseCmd} --insecure`
        : baseCmd;

    const masterOrigin =
      typeof window !== "undefined"
        ? `${window.location.origin}${getBasePath()}`
        : "https://<master-host>:18080";
    const manualCmd = `sbox-panel agent --master "${masterOrigin}" --token "${activeOnboarding.token}" --data-dir /var/lib/sbox-agent${appendInsecure ? " --insecure" : ""}`;
    return { installCmd, manualCmd };
  }, [activeOnboarding, appendInsecure]);

  return (
    <>
      <Modal
        open={open}
        onClose={() => !creating && onClose()}
        title="添加远程 VPS 节点"
        description="输入节点名称即可生成一键接入命令，被管 VPS 无需开放任何面板端口"
        size="md"
        footer={
          <>
            <Button
              variant="ghost"
              size="sm"
              disabled={creating}
              onClick={onClose}
            >
              取消
            </Button>
            <Button
              type="submit"
              form="shared-add-node-form"
              variant="primary"
              size="sm"
              loading={creating}
            >
              创建并生成命令
            </Button>
          </>
        }
      >
        <form id="shared-add-node-form" onSubmit={handleCreateNode} className="space-y-4">
          <Field
            label="节点名称"
            htmlFor="shared-node-add-name"
            hint="唯一标识，例如 jp-tokyo、us-gcp、hk-cmi"
          >
            <Input
              id="shared-node-add-name"
              value={addName}
              onChange={(e) => setAddName(e.target.value)}
              placeholder="jp-tokyo"
              className="font-mono"
              required
              autoFocus
            />
          </Field>

          <Disclosure title="高级选项" summary="公网 IP 将在节点连上后自动上报">
            <div className="grid gap-3.5 sm:grid-cols-2">
              <Field label="公网 IPv4（可选）" htmlFor="shared-node-add-v4">
                <Input
                  id="shared-node-add-v4"
                  value={addIpv4}
                  onChange={(e) => setAddIpv4(e.target.value)}
                  placeholder="留空自动上报"
                  className="font-mono text-xs"
                />
              </Field>
              <Field label="公网 IPv6（可选）" htmlFor="shared-node-add-v6">
                <Input
                  id="shared-node-add-v6"
                  value={addIpv6}
                  onChange={(e) => setAddIpv6(e.target.value)}
                  placeholder="留空自动上报"
                  className="font-mono text-xs"
                />
              </Field>
            </div>

            <Field label="备注（可选）" htmlFor="shared-node-add-note">
              <Input
                id="shared-node-add-note"
                value={addNote}
                onChange={(e) => setAddNote(e.target.value)}
                placeholder="东京 IIJ 线路 · 1C1G"
              />
            </Field>
          </Disclosure>
        </form>
      </Modal>

      <Modal
        open={activeOnboarding !== null}
        onClose={closeOnboarding}
        title={`远程节点接入命令 · ${activeOnboarding?.nodeName ?? ""}`}
        description="密钥仅展示一次；在目标 VPS 上以 root 执行下方命令即可完成部署并自动回连"
        size="lg"
        footer={
          <Button variant="primary" size="sm" onClick={closeOnboarding}>
            完成
          </Button>
        }
      >
        {activeOnboarding && onboardingCommands && (
          <div className="space-y-4 text-xs">
            <div className="flex items-start gap-2.5 rounded-md border border-ok/35 bg-ok/10 p-3">
              <ShieldCheck className="mt-0.5 h-4 w-4 shrink-0 text-ok" />
              <div className="leading-relaxed text-ink-secondary">
                <span className="font-medium text-ink">零入站暴露 & 断网自治：</span>
                被管 VPS 无需放行管理端口；Agent 启动后主动回连主控，主控重启时节点本地{" "}
                <code className="font-mono text-ink">sing-box</code> 仍独立运行不中断。
              </div>
            </div>

            <div className="space-y-2">
              <div className="flex items-center justify-between gap-2">
                <span className="flex items-center gap-1.5 font-medium text-ink">
                  <Terminal className="h-3.5 w-3.5 text-accent" />
                  一键安装命令（在目标 VPS 以 root 执行）
                </span>
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() =>
                    void copyValue("onb-install", onboardingCommands.installCmd, "一键安装命令")
                  }
                >
                  {copiedKey === "onb-install" ? (
                    <Check className="h-3.5 w-3.5" />
                  ) : (
                    <Copy className="h-3.5 w-3.5" />
                  )}
                  {copiedKey === "onb-install" ? "已复制" : "复制一键命令"}
                </Button>
              </div>
              <pre className="overflow-x-auto rounded-md border border-hairline bg-recessed p-3 font-mono text-[11px] leading-relaxed text-ink">
                {onboardingCommands.installCmd}
              </pre>
            </div>

            <Disclosure
              title="更多接入方式"
              summary={appendInsecure ? "已启用 --insecure · 含手动命令与原始密钥" : "自签 HTTPS 开关、手动启动命令与原始密钥"}
            >
              <div className="flex items-center justify-between rounded-md border border-hairline bg-surface px-3.5 py-2.5">
                <div>
                  <div className="font-medium text-ink">主控使用自签 HTTPS 证书 (--insecure)</div>
                  <div className="text-[11px] text-ink-muted">
                    若主控启用了自签 TLS 证书，开启此项会在命令中追加 --insecure
                  </div>
                </div>
                <Switch
                  checked={appendInsecure}
                  onChange={setAppendInsecure}
                  label="追加 --insecure 参数"
                />
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="font-medium text-ink-secondary">
                    手动命令行启动（已有 sbox-panel 二进制时）
                  </span>
                  <Button
                    variant="outline"
                    size="xs"
                    onClick={() =>
                      void copyValue("onb-manual", onboardingCommands.manualCmd, "手动启动命令")
                    }
                  >
                    {copiedKey === "onb-manual" ? (
                      <Check className="h-3 w-3 text-ok" />
                    ) : (
                      <Copy className="h-3 w-3" />
                    )}
                    复制
                  </Button>
                </div>
                <pre className="overflow-x-auto rounded-md border border-hairline bg-surface p-3 font-mono text-[11px] leading-relaxed text-ink-secondary">
                  {onboardingCommands.manualCmd}
                </pre>
              </div>

              <div className="space-y-1.5">
                <div className="flex items-center justify-between">
                  <span className="text-ink-muted">节点接入密钥</span>
                  <Button
                    variant="ghost"
                    size="xs"
                    onClick={() => void copyValue("onb-token", activeOnboarding.token, "节点密钥")}
                  >
                    {copiedKey === "onb-token" ? (
                      <Check className="h-3 w-3 text-ok" />
                    ) : (
                      <Copy className="h-3 w-3" />
                    )}
                    复制密钥
                  </Button>
                </div>
                <code className="block truncate rounded border border-hairline bg-surface px-3 py-2 font-mono text-[11px] text-ink">
                  {activeOnboarding.token}
                </code>
              </div>
            </Disclosure>
          </div>
        )}
      </Modal>
    </>
  );
}
