import { useState } from "react"
import { useQuery } from "@tanstack/react-query"
import { useSearchParams } from "react-router"
import { Card, CardContent } from "darkraise-ui/components/card"
import { toast } from "darkraise-ui/components/sonner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "darkraise-ui/components/tabs"
import { Container } from "lucide-react"
import { readResource } from "@/api/client"
import { ReviewDialog } from "@/components/review-dialog"
import { UpdateWindowForm } from "@/components/update-window-form"
import { SectionHeader } from "@/components/visual/section-header"
import { StatusDonut } from "@/components/visual/status-donut"
import { useFocusFallback } from "@/lib/return-focus"
import { useReviews, type Review } from "@/lib/reviews"
import { TAB_STRIP, useTabStrip } from "@/lib/tab-strip"
import { useCanOnHost } from "@/session/can"
import { ContainersTab } from "./containers-tab"
import { newImages, updateOf, type Offer, type ProjectUpdate } from "./image-updates"
import { ImagesTab } from "./images-tab"
import { NetworksTab } from "./networks-tab"
import { ProjectsTab } from "./projects-tab"
import { RegistriesTab } from "./registries-tab"
import { SIGN_IN, signedIn, signOutOf, type SignInTarget } from "./registries"
import { RegistryForm } from "./registry-form"
import { DOCKER_MODULE, containerSegments, dockerKey, type DockerContainer } from "./types"
import { NewImages } from "./updates"
import { useImageUpdates } from "./use-image-updates"
import { useRegistrySignIns } from "./use-registry-sign-ins"
import { VolumesTab } from "./volumes-tab"

const TABS: [id: string, label: string][] = [
  ["containers", "Containers"],
  ["images", "Images"],
  ["networks", "Networks"],
  ["volumes", "Volumes"],
  ["projects", "Projects"],
  ["registries", "Registries"],
]

// DockerPage is /hosts/:hostId/docker: one tab for each kind of Docker
// object on the host, and one for its registry sign-ins. The address names the
// chosen tab as ?tab=, so another page can link to one.
export function DockerPage({ hostId }: { hostId: string }) {
  const admin = useCanOnHost("admin")
  const tabs = TABS.filter(([id]) => admin || id !== "registries")
  const [params, setParams] = useSearchParams()
  const [tab] = tabs.find(([id]) => id === params.get("tab")) ?? tabs[0]!
  const strip = useTabStrip(tab)
  const containers = useQuery({
    queryKey: dockerKey(hostId, "containers"),
    queryFn: () => readResource<{ containers: DockerContainer[] }>(hostId, DOCKER_MODULE, "containers"),
  })
  const updates = useImageUpdates(hostId)
  // The project whose update window is changed.
  const [windowOf, setWindowOf] = useState<ProjectUpdate | null>(null)
  const signIns = useRegistrySignIns(hostId, admin, updates.data?.refusedSignIns)
  // What the form of a sign-in was opened for.
  const [signIn, setSignIn] = useState<SignInTarget | null>(null)
  const reviews = useReviews<Review>({
    queryKey: ["resource", hostId],
    onLeave: () => {
      setWindowOf(null)
      setSignIn(null)
    },
    onCompleted: (id, of) => {
      if (of.action !== SIGN_IN) return false
      void signedIn(id, of).then((told) => toast(told))
      return true
    },
  })
  const { review } = reviews
  useFocusFallback(windowOf !== null || signIn !== null || review !== null)
  // A failed change of another tab can lead to the sign-ins, and its dialog goes with that tab.
  useFocusFallback(tab !== "registries")

  function signInFor({ registry, replace, why }: Offer) {
    const stored = signIns.data?.registries.find((s) => s.registry === registry)
    setSignIn({ registry, user: (replace && stored?.user) || "", replace, why })
  }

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
      <Tabs
        value={tab}
        onValueChange={(next) =>
          setParams(
            (now) => {
              now.set("tab", next)
              return now
            },
            { replace: true },
          )
        }
      >
        <TabsList ref={strip} aria-label="Docker" className={TAB_STRIP}>
          {tabs.map(([id, label]) => (
            <TabsTrigger key={id} value={id}>
              {label}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="containers">
          <ContainersTab hostId={hostId} updates={updates} onSignIn={signInFor} />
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
          <ProjectsTab hostId={hostId} updates={updates} isUpdating={isUpdating} onUpdate={update} onWindow={setWindowOf} onSignIn={signInFor} />
        </TabsContent>
        <TabsContent value="registries">
          <RegistriesTab read={signIns} onSignIn={setSignIn} onRemove={(registry) => reviews.open(signOutOf(registry))} />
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
      {signIn !== null && <RegistryForm hostId={hostId} target={signIn} hidden={review !== null} onCancel={() => setSignIn(null)} onReview={reviews.open} />}
      {/* An update belongs to the module whose action makes it. */}
      <ReviewDialog reviews={reviews} hostId={hostId} module={review === null ? DOCKER_MODULE : review.action.split(".")[0]!} />
    </div>
  )
}
