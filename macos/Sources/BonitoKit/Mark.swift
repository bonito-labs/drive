import CoreGraphics

/// The fish, in a 16 by 14 box with y down.
public enum Mark {
    public static let size = CGSize(width: 16, height: 14)

    public static var outline: CGPath {
        let path = CGMutablePath()
        func curve(_ a: (Double, Double), _ b: (Double, Double), _ end: (Double, Double)) {
            path.addCurve(to: CGPoint(x: end.0, y: end.1), control1: CGPoint(x: a.0, y: a.1), control2: CGPoint(x: b.0, y: b.1))
        }
        path.move(to: CGPoint(x: 16.1, y: 0.5))
        path.addLine(to: CGPoint(x: 16.1, y: 13.5))
        curve((8, 13.5), (2, 11.3), (0.6, 8.7))
        curve((0.2, 8), (1.2, 8.3), (1.3, 7.9))
        curve((1.3, 7.4), (0.1, 7.8), (0, 7.2))
        curve((0.8, 3.7), (8, 0.5), (16.1, 0.5))
        path.closeSubpath()
        return path
    }

    public static let eye = CGRect(x: 5, y: 5.5, width: 2, height: 2)

    /// The outline with the eye cut out. Fill with the even-odd rule.
    public static var body: CGPath {
        let path = CGMutablePath()
        path.addPath(outline)
        path.addEllipse(in: eye)
        return path
    }
}
