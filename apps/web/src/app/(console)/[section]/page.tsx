import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { sections } from "@/lib/sections";

type Props = { params: Promise<{ section: string }> };

async function findSection({ params }: Props) {
  const { section: slug } = await params;
  const section = sections.find((candidate) => candidate.slug === slug);
  if (!section?.planned) notFound();
  return { title: section.title, ...section.planned };
}

export async function generateMetadata(props: Props): Promise<Metadata> {
  return { title: (await findSection(props)).title };
}

export default async function SectionPage(props: Props) {
  const { title, summary, phase } = await findSection(props);
  return (
    <>
      <h1 className="text-xl font-semibold">{title}</h1>
      <div className="border-line bg-panel mt-6 rounded-lg border p-4 text-sm">
        <p>Not built yet</p>
        <p className="text-secondary mt-2">
          {summary} Planned for phase {phase}.
        </p>
      </div>
    </>
  );
}
