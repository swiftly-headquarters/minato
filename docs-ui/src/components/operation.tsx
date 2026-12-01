import { useState } from "react"
import { ArrowRightIcon, LockIcon, TriangleAlertIcon } from "lucide-react"
import { grpcID } from "@/lib/protocols"
import { type Op, type Param, type Response, constraints, example, preferredMedia, requirements, resolve, typeLabel } from "@/lib/openapi"
import { hrefOf, useDocs } from "@/lib/state"
import { useIsMobile } from "@/hooks/use-mobile"
import { Accordion, AccordionContent, AccordionItem, AccordionTrigger } from "@/components/ui/accordion"
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { Badge } from "@/components/ui/badge"
import { CodeBlockCopyButton } from "@/components/ui/code-block"
import { Item, ItemActions, ItemContent, ItemMedia } from "@/components/ui/item"
import { Pagination, PaginationContent, PaginationItem, PaginationNext, PaginationPrevious } from "@/components/ui/pagination"
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "@/components/ui/resizable"
import { ScrollArea } from "@/components/ui/scroll-area"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Code, Markdown, Method, Path, Status } from "@/components/bits"
import { Console } from "@/components/console"
import { SchemaBody } from "@/components/schema"

const groups: [Param["in"], string][] = [
  ["path", "Path parameters"],
  ["query", "Query parameters"],
  ["header", "Headers"],
  ["cookie", "Cookies"],
]

const sortedCodes = (responses?: Record<string, Response>) =>
  Object.keys(responses ?? {}).sort((a, b) => (a === "default" ? 1 : b === "default" ? -1 : a.localeCompare(b)))

export function OperationPage({ op }: { op: Op }) {
  return <Split reference={<Reference op={op} />} console={<Console key={op.id} op={op} />} />
}

export function Split({ reference, console }: { reference: React.ReactNode; console: React.ReactNode }) {
  const mobile = useIsMobile()
  return (
    <ResizablePanelGroup orientation={mobile ? "vertical" : "horizontal"} className="h-full">
      <ResizablePanel defaultSize="52%" minSize="28%">
        <ScrollArea className="h-full">{reference}</ScrollArea>
      </ResizablePanel>
      <ResizableHandle withHandle />
      <ResizablePanel defaultSize="48%" minSize="28%">
        {console}
      </ResizablePanel>
    </ResizablePanelGroup>
  )
}

function Reference({ op }: { op: Op }) {
  const { spec, ops, protocols } = useDocs()
  const reqs = requirements(spec, op).filter((r) => Object.keys(r).length)
  const rpc = protocols.grpc?.methods.find((m) => m.operation && m.operation === op.operationId)
  const bodyTypes = Object.keys(op.requestBody?.content ?? {})
  const [media, setMedia] = useState(preferredMedia(op.requestBody?.content))
  const at = ops.findIndex((o) => o.id === op.id)
  const prev = ops[at - 1]
  const next = ops[at + 1]
  return (
    <div className="space-y-6 p-6">
      <header className="space-y-3">
        <h1 className="text-2xl font-semibold tracking-tight">{op.summary || op.path}</h1>
        <Item variant="outline" size="sm">
          <ItemMedia>
            <Method method={op.method} />
          </ItemMedia>
          <ItemContent>
            <Path path={op.path} />
          </ItemContent>
          <ItemActions>
            <CodeBlockCopyButton value={op.path} />
          </ItemActions>
        </Item>
      </header>

      {op.deprecated && (
        <Alert>
          <TriangleAlertIcon />
          <AlertTitle>Deprecated</AlertTitle>
          <AlertDescription>This operation is going away. Avoid it in new code.</AlertDescription>
        </Alert>
      )}
      {reqs.length > 0 && (
        <Alert>
          <LockIcon />
          <AlertTitle>Authentication required</AlertTitle>
          <AlertDescription>
            {reqs.map((r) => Object.keys(r).join(" + ")).join(" or ")}. Set the credentials in the Try it tab or under Auth at the top.
          </AlertDescription>
        </Alert>
      )}
      {rpc && (
        <Alert>
          <ArrowRightIcon />
          <AlertTitle>Also a gRPC method</AlertTitle>
          <AlertDescription>
            <a href={hrefOf(grpcID(rpc.name))} className="underline underline-offset-4">
              {rpc.name}
            </a>{" "}
            ({rpc.kind === "unary" ? "unary" : `${rpc.kind} stream`}) serves the same handler: a gRPC call is turned into this request, so its middleware, security and validation apply.
          </AlertDescription>
        </Alert>
      )}
      <Markdown text={op.description} />

      {groups.map(([where, title]) => {
        const params = op.parameters?.filter((p) => p.in === where) ?? []
        return params.length ? (
          <section key={where} className="space-y-2">
            <h2 className="text-sm font-semibold">{title}</h2>
            <ParamTable params={params} />
          </section>
        ) : null
      })}

      {op.requestBody && media && (
        <section className="space-y-2">
          <div className="flex items-center justify-between gap-3">
            <h2 className="flex items-center gap-2 text-sm font-semibold">
              Request body
              {op.requestBody.required && <Badge variant="destructive">required</Badge>}
            </h2>
            {bodyTypes.length > 1 ? (
              <Select value={media} onValueChange={(v) => setMedia(v as string)}>
                <SelectTrigger size="sm" className="h-7 font-mono text-xs">
                  <SelectValue />
                </SelectTrigger>
                <SelectContent align="end">
                  {bodyTypes.map((t) => (
                    <SelectItem key={t} value={t} className="font-mono text-xs">
                      {t}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            ) : (
              <Badge variant="outline" className="font-mono">
                {media}
              </Badge>
            )}
          </div>
          <SchemaBody schema={op.requestBody.content[media]?.schema} />
        </section>
      )}

      <section className="space-y-2">
        <h2 className="text-sm font-semibold">Responses</h2>
        <ResponseList op={op} />
      </section>

      {(prev || next) && (
        <Pagination>
          <PaginationContent className="w-full justify-between">
            <PaginationItem>{prev && <PaginationPrevious href={hrefOf(prev.id)} />}</PaginationItem>
            <PaginationItem>{next && <PaginationNext href={hrefOf(next.id)} />}</PaginationItem>
          </PaginationContent>
        </Pagination>
      )}
    </div>
  )
}

function ParamTable({ params }: { params: Param[] }) {
  const { spec } = useDocs()
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Type</TableHead>
          <TableHead>Details</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {params.map((p) => {
          const rules = constraints(resolve(spec, p.schema))
          return (
            <TableRow key={p.name}>
              <TableCell className="align-top">
                <span className="flex flex-wrap items-center gap-1.5">
                  <code className="font-mono font-medium">{p.name}</code>
                  {p.required && <Badge variant="destructive">required</Badge>}
                </span>
              </TableCell>
              <TableCell className="align-top font-mono text-xs">{typeLabel(spec, p.schema)}</TableCell>
              <TableCell className="align-top whitespace-normal">
                <span className="flex flex-wrap items-center gap-1.5">
                  {rules.map((r) => (
                    <Badge key={r} variant="outline" className="font-mono">
                      {r}
                    </Badge>
                  ))}
                </span>
                <Markdown text={p.description} className="mt-1" />
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

function exampleText(media: string | undefined, value: unknown) {
  if (!media) return ""
  if (media === "text/event-stream") return `event: message\ndata: ${typeof value === "string" ? value : JSON.stringify(value)}\n`
  if (media === "application/octet-stream" || media.includes("protobuf")) return ""
  return JSON.stringify(value, null, 2)
}

function ResponseList({ op }: { op: Op }) {
  const { spec } = useDocs()
  const codes = sortedCodes(op.responses)
  return (
    <Accordion defaultValue={codes.slice(0, 1)}>
      {codes.map((code) => {
        const r = op.responses![code]
        const media = preferredMedia(r.content)
        const schema = media ? r.content![media].schema : undefined
        const text = exampleText(media, example(spec, schema))
        return (
          <AccordionItem key={code} value={code}>
            <AccordionTrigger>
              <span className="flex min-w-0 flex-1 items-center gap-3">
                <Status code={code} />
                <span className="truncate font-normal">{r.description}</span>
                {media && (
                  <Badge variant="outline" className="ms-auto font-mono">
                    {media}
                  </Badge>
                )}
              </span>
            </AccordionTrigger>
            <AccordionContent className="space-y-3">
              {Object.entries(r.headers ?? {}).length > 0 && (
                <Table>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Header</TableHead>
                      <TableHead>Type</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {Object.entries(r.headers ?? {}).map(([name, h]) => (
                      <TableRow key={name}>
                        <TableCell className="font-mono">{name}</TableCell>
                        <TableCell className="font-mono text-xs">{typeLabel(spec, h.schema)}</TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
              {schema && <SchemaBody schema={schema} />}
              {text && <Code code={text} lang="json" title="Example" />}
              {!media && <p className="text-sm text-muted-foreground">No body.</p>}
            </AccordionContent>
          </AccordionItem>
        )
      })}
    </Accordion>
  )
}
