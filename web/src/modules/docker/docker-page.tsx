import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { Card, CardContent } from "darkraise-ui/components/card"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Container } from "lucide-react"
import { readResource } from "@/api/client"
import { ReviewDialog } from "@/components/review-dialog"
import { UpdateWindowForm } from "@/components/update-window-form"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusDonut } from "@/components/visual/status-donut"
import { useFocusFallback } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import { ContainersTab } from "./containers-tab"
import { newImages, updateOf, type ProjectUpdate } from "./image-updates"
import { ImagesTab } from "./images-tab"
import { NetworksTab } from "./networks-tab"
import { ProjectsTab } from "./projects-tab"
import { DOCKER_MODULE, containerSegments, dockerKey, type DockerContainer } from "./types"
import { NewImages } from "./updates"
import { useImageUpdates } from "./use-image-updates"
import { VolumesTab } from "./volumes-tab"

// DockerPage is /hosts/:hostId/docker: one tab for each kind of Docker
// object on the host.
export function DockerPage({ hostId }: { hostId: string }) {
  const containers = useQuery({
    queryKey: dockerKey(hostId, "containers"),
    queryFn: () => readResource<{ containers: DockerContainer[] }>(hostId, DOCKER_MODULE, "containers"),
  })
  const updates = useImageUpdates(hostId)
  // The project whose update window is changed.
  const [windowOf, setWindowOf] = useState<ProjectUpdate | null>(null)
  const reviews = useReviews<Review>({ queryKey: ["resource", hostId], onLeave: () => setWindowOf(null) })
  const { review } = reviews
  useFocusFallback(windowOf !== null || review !== null)

  function update(project: ProjectUpdate) {
    const images = updates.data === undefined ? [] : newImages(updates.data, project.project, containers.data?.containers ?? [])
    reviews.open({ ...updateOf(project), note: images.length === 0 ? undefined : <NewImages images={images} /> })
  }

  function isUpdating(project: ProjectUpdate) {
    const { title } = updateOf(project)
    return reviews.running.some((r) => r.review.title === title)
  }

  return (
    <div className="flex flex-col gap-4">
      <SectionHeader icon={Container} title="Docker" status={containers.isSuccess ? { status: "ok", label: "Running" } : undefined} />
      {containers.data !== undefined && (
        <div className="grid grid-cols-1 gap-4 md:grid-cols-2 xl:grid-cols-4">
          <Card role="region" aria-label="Containers summary">
            <CardContent className="p-4">
              <StatusDonut label="Containers" segments={containerSegments(containers.data.containers)} />
            </CardContent>
          </Card>
        </div>
      )}
      <Tabs defaultValue="containers">
        <TabsList aria-label="Docker" className="max-w-full justify-start overflow-x-auto">
          <TabsTrigger value="containers">Containers</TabsTrigger>
          <TabsTrigger value="images">Images</TabsTrigger>
          <TabsTrigger value="networks">Networks</TabsTrigger>
          <TabsTrigger value="volumes">Volumes</TabsTrigger>
          <TabsTrigger value="projects">Projects</TabsTrigger>
        </TabsList>
        <TabsContent value="containers">
          <ContainersTab hostId={hostId} updates={updates} />
        </TabsContent>
        <TabsContent value="images">
          <ImagesTab hostId={hostId} />
        </TabsContent>
        <TabsContent value="networks">
          <NetworksTab hostId={hostId} />
        </TabsContent>
        <TabsContent value="volumes">
          <VolumesTab hostId={hostId} />
        </TabsContent>
        <TabsContent value="projects">
          <ProjectsTab hostId={hostId} updates={updates} isUpdating={isUpdating} onUpdate={update} onWindow={setWindowOf} />
        </TabsContent>
      </Tabs>
      {windowOf !== null && (
        <UpdateWindowForm
          hostId={hostId}
          action="docker.project.autoupdate"
          target={{ project: windowOf.project }}
          name={windowOf.project}
          start={windowOf.windowStart}
          end={windowOf.windowEnd}
          description="Daily, on the host's clock. Darkpanel updates once per new image."
          hidden={review !== null}
          onCancel={() => setWindowOf(null)}
          onReview={reviews.open}
        />
      )}
      {/* An update belongs to the module whose action makes it. */}
      <ReviewDialog reviews={reviews} hostId={hostId} module={review === null ? DOCKER_MODULE : review.action.split(".")[0]!} />
    </div>
  )
}
