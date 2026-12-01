import { AnchorIcon, BotIcon, BoxesIcon, HistoryIcon, HomeIcon, NetworkIcon } from "lucide-react"
import { grpcID, toolID } from "@/lib/protocols"
import { hrefOf, useDocs } from "@/lib/state"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInput,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
} from "@/components/ui/sidebar"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { KindBadge, Method, ToolBadge } from "@/components/bits"

export function AppSidebar() {
  const { spec, protocols, tags, ops, route, go, filter, setFilter, methods, setMethods, history } = useDocs()
  const needle = filter.trim().toLowerCase()
  const shown = (o: (typeof ops)[number]) =>
    (!methods.length || methods.includes(o.method)) && (!needle || `${o.summary} ${o.path} ${o.method} ${o.id}`.toLowerCase().includes(needle))
  const present = [...new Set(ops.map((o) => o.method))]
  const models = Object.keys(spec.components?.schemas ?? {}).length
  const visible = tags.map((t) => ({ ...t, ops: t.ops.filter(shown) })).filter((t) => t.ops.length)
  const here = route.kind === "op" ? route.op.id : ""
  const matches = (...parts: (string | undefined)[]) => !methods.length && (!needle || parts.join(" ").toLowerCase().includes(needle))
  const rpcs = (protocols.grpc?.methods ?? []).filter((m) => matches(m.name, m.summary, m.route))
  const tools = (protocols.mcp?.tools ?? []).filter((t) => matches(t.name, t.title, t.description, t.route))
  return (
    <Sidebar>
      <SidebarHeader className="gap-3">
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton size="lg" onClick={() => go("introduction")}>
              <AnchorIcon />
              <span className="grid flex-1 text-left leading-tight">
                <span className="truncate font-semibold">{spec.info.title}</span>
                <span className="truncate font-mono text-xs text-muted-foreground">v{spec.info.version}</span>
              </span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
        <SidebarInput placeholder="Filter operations…" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Filter operations" />
        {present.length > 1 && (
          <ToggleGroup multiple variant="outline" size="sm" spacing={1} value={methods} onValueChange={(v) => setMethods(v as string[])} className="flex-wrap">
            {present.map((m) => (
              <ToggleGroupItem key={m} value={m} aria-label={`Only ${m}`} className="font-mono text-[0.65rem] uppercase">
                {m === "delete" ? "del" : m}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        )}
      </SidebarHeader>
      <SidebarContent>
        <SidebarGroup>
          <SidebarGroupContent>
            <SidebarMenu>
              <SidebarMenuItem>
                <SidebarMenuButton isActive={route.kind === "overview"} onClick={() => go("introduction")}>
                  <HomeIcon />
                  Overview
                </SidebarMenuButton>
              </SidebarMenuItem>
              {protocols.grpc && (
                <SidebarMenuItem>
                  <SidebarMenuButton isActive={route.kind === "grpc"} onClick={() => go("grpc")}>
                    <NetworkIcon />
                    gRPC
                  </SidebarMenuButton>
                  <SidebarMenuBadge>{protocols.grpc.methods.length}</SidebarMenuBadge>
                </SidebarMenuItem>
              )}
              {protocols.mcp && (
                <SidebarMenuItem>
                  <SidebarMenuButton isActive={route.kind === "mcp"} onClick={() => go("mcp")}>
                    <BotIcon />
                    MCP
                  </SidebarMenuButton>
                  <SidebarMenuBadge>{protocols.mcp.tools.length}</SidebarMenuBadge>
                </SidebarMenuItem>
              )}
              {models > 0 && (
                <SidebarMenuItem>
                  <SidebarMenuButton isActive={route.kind === "models" || route.kind === "model"} onClick={() => go("models")}>
                    <BoxesIcon />
                    Models
                  </SidebarMenuButton>
                  <SidebarMenuBadge>{models}</SidebarMenuBadge>
                </SidebarMenuItem>
              )}
              <SidebarMenuItem>
                <SidebarMenuButton isActive={route.kind === "history"} onClick={() => go("history")}>
                  <HistoryIcon />
                  History
                </SidebarMenuButton>
                {history.length > 0 && <SidebarMenuBadge>{history.length}</SidebarMenuBadge>}
              </SidebarMenuItem>
            </SidebarMenu>
          </SidebarGroupContent>
        </SidebarGroup>
        {visible.map((tag) => (
          <SidebarGroup key={tag.name}>
            <SidebarGroupLabel render={tag.name ? <a href={hrefOf(`tag/${tag.name}`)} /> : undefined} className="capitalize">
              {tag.name || "Operations"}
            </SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {tag.ops.map((op) => (
                  <SidebarMenuItem key={op.id}>
                    <SidebarMenuButton isActive={here === op.id} onClick={() => go(op.id)} className={op.deprecated ? "line-through" : undefined}>
                      <Method method={op.method} className="w-14 justify-center" />
                      <span className="truncate">{op.summary || op.path}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        ))}
        {rpcs.length > 0 && (
          <SidebarGroup>
            <SidebarGroupLabel render={<a href={hrefOf("grpc")} />}>gRPC</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {rpcs.map((m) => (
                  <SidebarMenuItem key={m.name}>
                    <SidebarMenuButton isActive={route.kind === "rpc" && route.rpc.name === m.name} onClick={() => go(grpcID(m.name))}>
                      <KindBadge kind={m.kind} className="w-14 justify-center" />
                      <span className="truncate">{m.summary || m.name}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        )}
        {tools.length > 0 && (
          <SidebarGroup>
            <SidebarGroupLabel render={<a href={hrefOf("mcp")} />}>MCP</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {tools.map((t) => (
                  <SidebarMenuItem key={t.name}>
                    <SidebarMenuButton isActive={route.kind === "tool" && route.tool.name === t.name} onClick={() => go(toolID(t.name))}>
                      <ToolBadge className="w-14 justify-center" />
                      <span className="truncate">{t.title || t.name}</span>
                    </SidebarMenuButton>
                  </SidebarMenuItem>
                ))}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        )}
        {!visible.length && !rpcs.length && !tools.length && <p className="px-4 py-6 text-center text-sm text-muted-foreground">No operation matches.</p>}
      </SidebarContent>
      <SidebarFooter>
        <p className="px-2 text-xs text-muted-foreground">
          Powered by <span className="font-medium text-foreground">minato</span>
        </p>
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}
