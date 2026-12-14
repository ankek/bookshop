/**
 * A minimal, genuinely valid PDF carrying an Info dictionary.
 *
 * The server reads PDF metadata with pdfcpu, which parses the cross-reference
 * table — a hand-waved byte string would be rejected as malformed and the
 * fixture would silently yield no metadata rather than failing the test. So
 * this assembles one object at a time and records each object's real offset.
 */
export function pdf(info: { title: string; author: string; producer: string }): Buffer {
  const objects = [
    '<< /Type /Catalog /Pages 2 0 R >>',
    '<< /Type /Pages /Kids [3 0 R] /Count 1 >>',
    '<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << >> >>',
    `<< /Title (${escape(info.title)}) /Author (${escape(info.author)}) ` +
      `/Producer (${escape(info.producer)}) >>`,
  ];

  let body = '%PDF-1.4\n';
  const offsets: number[] = [];
  objects.forEach((object, i) => {
    offsets.push(body.length);
    body += `${i + 1} 0 obj\n${object}\nendobj\n`;
  });

  const startxref = body.length;
  body += `xref\n0 ${objects.length + 1}\n0000000000 65535 f \n`;
  for (const offset of offsets) {
    body += `${String(offset).padStart(10, '0')} 00000 n \n`;
  }
  body +=
    `trailer\n<< /Size ${objects.length + 1} /Root 1 0 R /Info ${objects.length} 0 R >>\n` +
    `startxref\n${startxref}\n%%EOF\n`;

  return Buffer.from(body, 'latin1');
}

/** PDF string literals are parenthesised, so the delimiters must be escaped. */
function escape(value: string): string {
  return value.replace(/([\\()])/g, '\\$1');
}
