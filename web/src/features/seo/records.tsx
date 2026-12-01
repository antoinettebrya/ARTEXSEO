"use client";

import type { ReactNode } from "react";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { t } from "@/i18n";
import { useSEO, useSEORequest, sitePath } from "./session";

export interface ConsoleRow {
  id: string;
  label: string;
  state: string;
  detail: string;
  at?: string;
}

export function Notice({ children, error = false }: { children: ReactNode; error?: boolean }) {
  return (
    <Card>
      <CardContent
        className={error ? "p-5 text-destructive text-sm" : "p-5 text-muted-foreground text-sm"}
        role={error ? "alert" : "status"}
      >
        {children}
      </CardContent>
    </Card>
  );
}

export function RecordTable({ rows, choose }: { rows: ConsoleRow[]; choose?: (row: ConsoleRow) => void }) {
  if (rows.length === 0) return <Notice>{t("No saved records for this site.")}</Notice>;
  return (
    <Card className="overflow-hidden p-0">
      <div className="overflow-x-auto">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t("Name")}</TableHead>
              <TableHead>{t("Status")}</TableHead>
              <TableHead>{t("Details")}</TableHead>
              <TableHead>{t("Time")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((row) => (
              <TableRow key={row.id}>
                <TableCell className="max-w-80 whitespace-normal break-words">
                  {choose ? (
                    <button
                      type="button"
                      className="text-left font-medium underline-offset-4 hover:underline"
                      onClick={() => choose(row)}
                    >
                      {t(row.label)}
                    </button>
                  ) : (
                    t(row.label)
                  )}
                </TableCell>
                <TableCell>{row.state && <Badge variant="secondary">{t(row.state)}</Badge>}</TableCell>
                <TableCell className="max-w-80 whitespace-normal break-all text-muted-foreground">
                  {t(row.detail)}
                </TableCell>
                <TableCell className="whitespace-nowrap text-muted-foreground">
                  {row.at ? new Date(row.at).toLocaleString() : "—"}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </Card>
  );
}

export function SEOCollection({ kind }: { kind: string }) {
  const { site } = useSEO();
  const records = useSEORequest<{ rows: ConsoleRow[] }>(site ? sitePath(site.id) + "/collections/" + kind : null);
  if (records?.error) return <Notice error>{records.error}</Notice>;
  if (!records?.value) return <Notice>{t("Loading SEO records…")}</Notice>;
  return <RecordTable rows={records.value.rows} />;
}
