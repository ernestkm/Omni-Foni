import type { ReactNode } from "react";
import {
  mobile,
  type MobileResource,
  type RICAVerification,
  type WholesaleCommitment,
} from "../api";
import { money, shortId } from "../format";
import { useAsync } from "../useAsync";
import { Banner, Button, Empty, Panel, Spinner } from "../components/ui";

// Read-only MVNE views. Adapter health, bundle/OOB caps and settlement
// detail need HTTP facades on mnogateway, charging and billing first.

interface Column<T> {
  header: string;
  cell: (row: T) => ReactNode;
}

function Rows<T>({
  rows,
  loading,
  error,
  empty,
  columns,
  rowKey,
}: {
  rows: T[] | undefined;
  loading: boolean;
  error: string;
  empty: string;
  columns: Column<T>[];
  rowKey: (row: T) => string;
}) {
  if (error) return <Banner>{error}</Banner>;
  if (loading && !rows) return <Spinner />;
  if (!rows || rows.length === 0) return <Empty title={empty} />;
  return (
    <div className="table-wrap">
      <table className="grid-table">
        <thead>
          <tr>
            {columns.map((column) => (
              <th key={column.header}>{column.header}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={rowKey(row)}>
              {columns.map((column) => (
                <td key={column.header}>{column.cell(row)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export function Mobile() {
  const resources = useAsync(() => mobile.resources(), []);
  const rica = useAsync(() => mobile.rica(), []);
  const wholesale = useAsync(() => mobile.commitments(), []);
  return (
    <>
      <Panel
        title="Mobile inventory"
        meta="SIM cards, eSIM profiles and MSISDNs"
        actions={
          <Button variant="quiet" onClick={resources.reload}>
            Reload
          </Button>
        }
      >
        <Rows<MobileResource>
          rows={resources.data}
          loading={resources.loading}
          error={resources.error}
          empty="No mobile resources"
          rowKey={(row) => row.resource_id}
          columns={[
            { header: "Kind", cell: (row) => row.resource_kind },
            { header: "ICCID", cell: (row) => row.iccid ?? "–" },
            { header: "IMSI", cell: (row) => row.imsi ?? "–" },
            { header: "MSISDN", cell: (row) => row.msisdn ?? "–" },
            { header: "MNO", cell: (row) => row.mno_code || "–" },
            { header: "Lifecycle", cell: (row) => row.lifecycle_state },
            { header: "Port-in", cell: (row) => row.port_in_status },
          ]}
        />
      </Panel>

      <Panel
        title="RICA verifications"
        meta="Subscriber identity checks; document numbers are masked"
        actions={
          <Button variant="quiet" onClick={rica.reload}>
            Reload
          </Button>
        }
      >
        <Rows<RICAVerification>
          rows={rica.data}
          loading={rica.loading}
          error={rica.error}
          empty="No RICA verifications"
          rowKey={(row) => row.rica_verification_id}
          columns={[
            { header: "Party", cell: (row) => shortId(row.party_id) },
            { header: "Status", cell: (row) => row.status },
            { header: "Document", cell: (row) => `${row.document_type} ${row.document_reference_masked}` },
            { header: "Proof of address", cell: (row) => row.proof_of_address_status },
            { header: "Expires", cell: (row) => row.expires_at ?? "–" },
          ]}
        />
      </Panel>

      <Panel
        title="Wholesale pools"
        meta="MVNA commitments and their MVNO allocations"
        actions={
          <Button variant="quiet" onClick={wholesale.reload}>
            Reload
          </Button>
        }
      >
        <Rows<WholesaleCommitment>
          rows={wholesale.data}
          loading={wholesale.loading}
          error={wholesale.error}
          empty="No wholesale commitments"
          rowKey={(row) => row.commitment_id}
          columns={[
            { header: "Period", cell: (row) => row.period },
            { header: "MNO", cell: (row) => row.mno_code },
            { header: "Committed", cell: (row) => money(row.committed_minor, row.currency) },
            { header: "Allocated", cell: (row) => money(row.allocated_minor, row.currency) },
            { header: "Remaining", cell: (row) => money(row.remaining_minor, row.currency) },
            { header: "Tenant", cell: (row) => shortId(row.tenant_id) },
          ]}
        />
      </Panel>
    </>
  );
}
