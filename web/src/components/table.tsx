import { createColumnHelper, tableFeatures, useTable, type ColumnDef, type RowData } from '@tanstack/react-table';

export const features = tableFeatures({});
export type Columns<T extends RowData> = ColumnDef<typeof features, T, any>[];
export const columnHelper = <T extends RowData>() => createColumnHelper<typeof features, T>();

const none: never[] = [];

// DataTable renders server-paged rows; paging and filters live in the caller.
export function DataTable<T extends RowData>({ columns, data }: { columns: Columns<T>; data?: T[] | null }) {
  const table = useTable({ features, columns, data: data ?? none });
  return (
    <div className="table-wrap">
      <table className="table">
        <thead>
          {table.getHeaderGroups().map((g) => (
            <tr key={g.id}>
              {g.headers.map((h) => (
                <th key={h.id}>{h.isPlaceholder ? null : <table.FlexRender header={h} />}</th>
              ))}
            </tr>
          ))}
        </thead>
        <tbody>
          {table.getRowModel().rows.map((row) => (
            <tr key={row.id}>
              {row.getAllCells().map((cell) => (
                <td key={cell.id}>
                  <table.FlexRender cell={cell} />
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
