// The gallery's screens. A step is the id of what to press, and "a|b" is
// whichever of the two is in view.
export const screens = [
  { name: "the list", path: "gallery.html" },
  { name: "one item", path: "gallery.html?selected=G5ZK", steps: ["row-G5ZK"] },
  { name: "an item to pack", path: "gallery.html?selected=K7Q2", steps: ["row-K7Q2"] },
  { name: "an item with no price", path: "gallery.html?selected=C8LN", steps: ["row-C8LN"] },
  { name: "several items", path: "gallery.html?selected=K7Q2,M3XD,R9TA" },
  { name: "selecting", path: "gallery.html", steps: ["select", "row-K7Q2", "row-R9TA"] },
  { name: "selecting none", path: "gallery.html?selected=K7Q2", steps: ["select", "row-K7Q2"] },
  { name: "a deleted item", path: "gallery.html?selected=G5ZK", steps: ["row-G5ZK", "act--Delete"] },
  { name: "the packing sheet", path: "gallery.html?selected=K7Q2&sheet=pack" },
  { name: "the places", path: "gallery.html", steps: ["places-open|places-more"], only: [900, 390] },
  { name: "long words in the list", path: "gallery.html?words=long" },
  { name: "long words in an item", path: "gallery.html?words=long&selected=G5ZK", steps: ["row-G5ZK"] },
  { name: "missing words in the list", path: "gallery.html?words=missing" },
  { name: "missing words in an item", path: "gallery.html?words=missing&selected=G5ZK", steps: ["row-G5ZK"] },
];